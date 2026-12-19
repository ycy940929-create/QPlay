package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"local/qplay/internal/quark"
	"local/qplay/internal/stream"
)

const (
	Running  = "running"
	Paused   = "paused"
	Complete = "complete"
	Failed   = "failed"
)

type Info struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Folder    string `json:"folder"`
	State     string `json:"state"`
	Error     string `json:"error"`
	Size      int64  `json:"size"`
	Done      int64  `json:"done"`
	Rate      int64  `json:"rate"`
	Active    int    `json:"active"`
	Limit     int    `json:"limit"`
	Available bool   `json:"available"`
	Start     int64  `json:"start"`
}
type Task struct {
	mu                       sync.Mutex
	index                    string
	rec                      record
	state, problem           string
	written, rate, delivered int64
	limit                    int
	verify, removed          bool
	file                     *os.File
	source                   *stream.Stream
	stop                     context.CancelFunc
	stopped                  chan struct{}
	changed                  chan struct{}
	kick                     chan struct{}
	urgent                   map[int]int
	cursor                   int
}

func newTask(dir string, r record) *Task {
	return &Task{index: filepath.Join(dir, r.Entry.ID+".json"), rec: r, state: Paused,
		changed: make(chan struct{}), kick: make(chan struct{}, 1), urgent: make(map[int]int)}
}
func (t *Task) Entry() quark.Entry { return t.rec.Entry }
func (t *Task) notify()            { close(t.changed); t.changed = make(chan struct{}) }

func (t *Task) Info() Info {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.rec.Entry
	info := Info{ID: e.ID, Name: e.Name, Size: e.Size, Folder: t.rec.Folder, State: t.state,
		Done: t.written, Rate: t.rate, Limit: t.limit, Error: t.problem}
	if t.source != nil {
		info.Active = t.source.Stats().Active
	}
	if t.rec.Final != "" {
		info.Name = t.rec.Final
	}
	return info
}

func (t *Task) Stats() stream.Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	var s stream.Stats
	if t.source != nil {
		s = t.source.Stats()
	}
	s.Delivered = t.delivered
	s.Cached = t.written
	s.Bytes = max(s.Bytes, t.written)
	s.LastError = t.problem
	if t.state == Paused {
		s.LastError = "下载已暂停，继续下载后可读取更多内容"
	}
	s.Span = Block
	return s
}

func (t *Task) LocalPath() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state != Complete {
		return "", errors.New("文件尚未下载完成")
	}
	p := t.path()
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() != t.rec.Entry.Size {
		return "", errMismatch
	}
	return p, nil
}

// Start takes ownership of src, including on failure. The caller serializes
// lifecycle operations. No player or browser request owns this context.
func (t *Task) Start(src *stream.Stream) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.removed || t.state == Complete || t.state == Running {
		src.Close()
		return errors.New("下载任务状态已改变")
	}
	st, err := os.Lstat(t.part())
	if err != nil || !st.Mode().IsRegular() || st.Size() > t.rec.Entry.Size {
		src.Close()
		return errMismatch
	}
	f, err := os.OpenFile(t.part(), os.O_RDWR, 0)
	if err != nil {
		src.Close()
		return errDisk
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.file, t.source, t.state, t.problem = f, src, Running, ""
	t.limit = stream.NewRamp().Limit()
	t.stop, t.stopped = cancel, make(chan struct{})
	t.notify()
	go t.run(ctx, src)
	return nil
}

func (t *Task) Pause() {
	t.mu.Lock()
	cancel, stopped := t.stop, t.stopped
	t.mu.Unlock()
	if cancel != nil {
		cancel()
		<-stopped
	}
}

// Remove deletes only the current task's private, incomplete data. An
// already published file is kept even if completion raced cancellation.
func (t *Task) Remove() error {
	t.Pause()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.rec.Final == "" {
		if err := os.Remove(t.part()); err != nil && !os.IsNotExist(err) {
			return errDisk
		}
	}
	if err := os.Remove(t.index); err != nil && !os.IsNotExist(err) {
		return errRecord
	}
	t.removed = true
	t.notify()
	return nil
}

func (t *Task) run(ctx context.Context, src *stream.Stream) {
	var err error
	if t.verify {
		err = t.check(ctx, true)
		if err == nil {
			t.mu.Lock()
			t.verify = false
			t.notify()
			t.mu.Unlock()
		}
	}
	if err == nil {
		err = t.receive(ctx, src)
	}
	src.Close()
	if err == nil {
		err = t.check(ctx, false)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	defer close(t.stopped)
	t.stop()
	t.stop = nil
	t.source = nil
	t.rate, t.limit = 0, 0
	if err == nil {
		err = t.publish()
	}
	if t.file != nil {
		if e := t.save(); e != nil {
			err = e
		}
		if e := t.file.Close(); e != nil {
			err = errDisk
		}
		t.file = nil
	}
	if t.state != Complete {
		t.state = Paused
		t.verify = true
		if err != nil && !errors.Is(err, context.Canceled) {
			t.state = Failed
			t.problem = err.Error()
		}
	} else if err != nil {
		t.problem = err.Error()
	}
	t.notify()
}

// All active downloads share a single upper bound. The transport also limits
// connections per host. A 128 KiB block belongs to exactly one worker.
var slots = make(chan struct{}, 256)
var buffers = sync.Pool{New: func() any { return new([Block]byte) }}

type result struct {
	index int
	buf   *[Block]byte
	err   error
}

func fetch(ctx context.Context, s *stream.Stream, index, length int, results chan<- result) {
	b := buffers.Get().(*[Block]byte)
	var err error
	select {
	case slots <- struct{}{}:
		err = s.ReadRange(ctx, int64(index)*Block, b[:length])
		<-slots
	case <-ctx.Done():
		err = ctx.Err()
	}
	results <- result{index, b, err}
}

// Choose a waiting reader's exact position first, then fill forward from
// its most recent seek. Once the tail is complete wrap and fill older gaps.
func (t *Task) next(active map[int]bool) int {
	for i := range t.urgent {
		if !t.has(i) && !active[i] {
			return i
		}
	}
	n := count(t.rec.Entry.Size)
	if t.written == 0 && n > 1 && active[0] && !active[n-1] && !t.has(n-1) {
		return n - 1
	}
	for range n {
		i := t.cursor
		t.cursor = (i + 1) % n
		if !t.has(i) && !active[i] {
			return i
		}
	}
	return -1
}
func (t *Task) receive(parent context.Context, s *stream.Stream) error {
	ctx, cancel := context.WithCancel(parent)
	active := map[int]bool{}
	results := make(chan result, 256)
	defer func() {
		cancel()
		for range len(active) {
			r := <-results
			buffers.Put(r.buf)
		}
	}()
	ramp := stream.NewRamp()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	last := time.Now()
	saved := last
	var bytes int64
	retries := make(map[int]bool)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.Blocked(); err != nil {
			return err
		}
		t.mu.Lock()
		for len(active) < t.limit {
			i := t.next(active)
			if i < 0 {
				break
			}
			active[i] = true
			go fetch(ctx, s, i, t.length(i), results)
		}
		t.mu.Unlock()
		if len(active) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.kick:
		case <-tick.C:
			now := time.Now()
			total := s.Stats().Bytes
			dt := now.Sub(last)
			ramp.Sample(dt, total-bytes)
			t.mu.Lock()
			t.rate = int64(float64(total-bytes) / dt.Seconds())
			t.limit = ramp.Limit()
			t.mu.Unlock()
			last, bytes = now, total
			if now.Sub(saved) >= 10*time.Second {
				if err := t.save(); err != nil {
					return err
				}
				saved = now
			}
		case r := <-results:
			delete(active, r.index)
			if r.err != nil {
				buffers.Put(r.buf)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := s.Blocked(); err != nil {
					return err
				}
				if retries[r.index] || len(retries) >= 8 {
					return r.err
				}
				retries[r.index] = true
				t.mu.Lock()
				t.cursor = r.index
				t.mu.Unlock()
				continue
			}
			delete(retries, r.index)
			b := r.buf[:t.length(r.index)]
			_, err := t.file.WriteAt(b, int64(r.index)*Block)
			if err != nil {
				buffers.Put(r.buf)
				return errDisk
			}
			t.mu.Lock()
			t.mark(r.index, b)
			t.notify()
			t.mu.Unlock()
			buffers.Put(r.buf)
		}
	}
}
