// Package stream presents one authorized, immutable file to a local media player.
// The caller binds the listener to loopback and validates the per-playback token.
package stream

import (
	"container/list"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Small cache blocks let the player start before a range finishes.
	chunkSize     = 32 << 10
	probeBlocks   = (64 << 10) / chunkSize
	rangeBlocks   = (512 << 10) / chunkSize
	parallel      = 4
	maxParallel   = 24  // Up to 12 MiB of active upstream ranges.
	pipelineLimit = 128 // Upper bound, reached only on sustained throughput gains.
	aheadLimit    = 20 << 20
	cacheLimit    = 32 << 20
	idleTimeout   = 15 * time.Second
)

// Stats never exposes the signed source URL, response body or request headers.
type Stats struct {
	Bytes     int64
	Cached    int64
	HTTP      int64
	LastError string
	Active    int
	Span      int64
	Delivered int64
}

type Stream struct {
	size       int64
	resolve    func(context.Context) (string, http.Header, error)
	ctx        context.Context
	cancel     context.CancelFunc
	client     *http.Client
	readers    chan struct{}
	targetRate atomic.Int64
	bytes      atomic.Int64
	delivered  atomic.Int64
	status     atomic.Int64

	mu         sync.Mutex
	current    *source
	renewing   chan struct{}
	retryAfter time.Time
	blocks     map[int64]*block
	lru        list.List
	cached     int64
	lastError  string
	queue      []*batch
	active     int
	limit      int
	frozen     bool
	blocked    error
	mode       string
	span       int64
	changed    chan struct{}
}

// A batch owns the pending cache blocks of one contiguous Range. Readers
// may share any subset. Published blocks are detached from their batch.
type batch struct {
	ctx    context.Context
	cancel context.CancelFunc
	blocks []*block
	refs   int
}

type block struct {
	index   int64
	refs    int
	pending *batch
	entry   *list.Element
	done    chan struct{}
	data    []byte
	err     error
}

func New(size int64, resolve func(context.Context) (string, http.Header, error)) *Stream {
	return NewWithTransport(size, resolve, mediaTransport(pipelineLimit))
}

func mediaTransport(limit int) http.RoundTripper {
	// Avoid coupling all the initial MKV probes to a single HTTP/2 connection.
	rt := http.DefaultTransport
	if base, ok := rt.(*http.Transport); ok {
		t := base.Clone()
		if t.TLSClientConfig != nil {
			// An initialized default transport may already advertise h2.
			t.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		t.Protocols = new(http.Protocols)
		t.Protocols.SetHTTP1(true)
		t.ForceAttemptHTTP2 = false
		t.MaxIdleConns = limit
		t.MaxIdleConnsPerHost = limit
		t.MaxConnsPerHost = limit
		t.ResponseHeaderTimeout = 12 * time.Second
		rt = t
	}
	return rt
}

// NewWithTransport allows a local playback test to supply a simulated CDN.
// The URL policy and redirect restrictions remain the same as in New.
func NewWithTransport(size int64, resolve func(context.Context) (string, http.Header, error), rt http.RoundTripper) *Stream {
	ctx, cancel := context.WithCancel(context.Background())
	return &Stream{
		size: size, resolve: resolve, ctx: ctx, cancel: cancel,
		client: &http.Client{
			Transport:     rt,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		readers: make(chan struct{}, parallel), limit: parallel,
		blocks: make(map[int64]*block),
		mode:   "auto", span: probeBlocks * chunkSize, changed: make(chan struct{}),
	}
}

// SetTargetRate supplies the expected playback throughput, in bytes per
// second. A non-positive value selects the default of 1 MiB/s.
func (s *Stream) SetTargetRate(bytesPerSecond int64) {
	s.targetRate.Store(bytesPerSecond)
}

func (s *Stream) Close() {
	s.cancel()
	s.client.CloseIdleConnections()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = nil
	s.queue = nil
	clear(s.blocks)
	s.lru.Init()
	s.cached = 0
}

func (s *Stream) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Bytes: s.bytes.Load(), Cached: s.cached, HTTP: s.status.Load(), LastError: s.lastError, Active: s.active, Span: s.span, Delivered: s.delivered.Load()}
}

// Reserve a run of missing blocks, stopping before the next shared one.
func (s *Stream) acquire(first, last int64) []*block {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.blocks[first]; b != nil {
		if b.pending != nil {
			b.refs++
			b.pending.refs++
		} else {
			s.lru.MoveToFront(b.entry)
		}
		return []*block{b}
	}
	if s.blocked != nil || s.ctx.Err() != nil {
		b := &block{index: first, err: s.blocked, done: make(chan struct{})}
		close(b.done)
		return []*block{b}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	job := &batch{ctx: ctx, cancel: cancel}
	for i := first; i <= last && s.blocks[i] == nil; i++ {
		b := &block{index: i, refs: 1, done: make(chan struct{}), pending: job}
		job.blocks = append(job.blocks, b)
		job.refs++
		s.blocks[i] = b
	}
	s.queue = append(s.queue, job)
	s.schedule()
	return job.blocks
}

func (s *Stream) release(window []*block) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range window {
		if job := b.pending; job != nil {
			b.refs--
			job.refs--
			if job.refs == 0 {
				s.discard(job)
			}
		}
	}
}

// The final reader has sought away. Keep the validated prefix, cancel any
// active HTTP request and remove an unstarted job from the scheduling queue.
func (s *Stream) discard(job *batch) {
	job.cancel()
	if i := slices.Index(s.queue, job); i >= 0 {
		s.queue = slices.Delete(s.queue, i, i+1)
	}
	for _, b := range job.blocks {
		if b.pending == job && s.blocks[b.index] == b {
			delete(s.blocks, b.index)
		}
	}
}

// Called under mu. The limit is shared across overlapping local GETs. Always
// dispatch in order so a speculative read cannot jump ahead of the first one.
func (s *Stream) schedule() {
	for len(s.queue) > 0 && (s.active < s.limit || s.blocked != nil) {
		job := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		if job.ctx.Err() != nil {
			continue
		}
		if s.blocked != nil {
			s.fail(job, s.blocked)
			job.cancel()
			continue
		}
		s.active++
		go s.load(job)
	}
}

func (s *Stream) load(job *batch) {
	defer job.cancel()
	err := s.fetch(job.ctx, job.blocks)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.fail(job, err)
	}
	s.active--
	s.schedule()
}

// Preserve published blocks when a later part of a transfer fails.
func (s *Stream) fail(job *batch, err error) {
	for _, b := range job.blocks {
		if b.pending != job {
			continue
		}
		if s.blocks[b.index] == b {
			delete(s.blocks, b.index)
		}
		b.pending, b.err = nil, err
		close(b.done)
	}
}

func (s *Stream) publish(b *block, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := b.pending
	job.refs -= b.refs
	b.pending = nil
	b.data = data
	close(b.done)
	if s.blocks[b.index] != b || job.ctx.Err() != nil {
		return
	}
	b.entry = s.lru.PushFront(b)
	s.cached += int64(len(data))
	for s.cached > cacheLimit {
		old := s.lru.Remove(s.lru.Back()).(*block)
		delete(s.blocks, old.index)
		s.cached -= int64(len(old.data))
		old.entry = nil
	}
	if job.refs == 0 && b != job.blocks[len(job.blocks)-1] {
		// A different reader only needed a prefix of the old window.
		s.discard(job)
	}
}

// Inclusive ends throughout, matching HTTP Content-Range. Only single video
// byte ranges are supported, including suffix probes for a container's index.
func parseRange(value string, size int64) (start, end int64, ok bool) {
	if value == "" {
		return 0, size - 1, size >= 0
	}
	unit, span, found := strings.Cut(value, "=")
	left, right, dash := strings.Cut(strings.TrimSpace(span), "-")
	if !found || !dash || !strings.EqualFold(unit, "bytes") || size <= 0 {
		return
	}
	if left == "" {
		n, err := strconv.ParseUint(right, 10, 63)
		if err != nil || n == 0 {
			return
		}
		return max(0, size-int64(n)), size - 1, true
	}
	n, err := strconv.ParseUint(left, 10, 63)
	if err != nil || int64(n) >= size {
		return
	}
	start, end = int64(n), size-1
	if right != "" {
		n, err = strconv.ParseUint(right, 10, 63)
		if err != nil || int64(n) < start {
			return
		}
		end = min(end, int64(n))
	}
	return start, end, true
}

func (s *Stream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.ctx.Err() != nil || s.size < 0 {
		w.WriteHeader(http.StatusGone)
		return
	}
	w.Header().Set("Accept-Ranges", "bytes")
	h := r.Header.Get("Range")
	start, end, ok := parseRange(h, s.size)
	if !ok || len(r.Header.Values("Range")) > 1 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", s.size))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	headers := func() {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		if h != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, s.size))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}
	if r.Method == http.MethodHead || s.size == 0 {
		headers()
		return
	}

	// Bound outstanding blocks even if several player connections seek at once.
	select {
	case s.readers <- struct{}{}:
		defer func() { <-s.readers }()
	default:
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	var window []*block
	defer func() { s.release(window) }()
	rc := http.NewResponseController(w)
	defer rc.SetWriteDeadline(time.Time{})
	next := start / chunkSize
	p := s.profile()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	// Issue the leading range first, but allow the other probes to start
	// after a short grace period if the first response itself is delayed.
	grace := time.NewTimer(150 * time.Millisecond)
	defer grace.Stop()
	first := true
	for pos := start; pos <= end; {
		span, limit := p.span/chunkSize, p.limit
		if first && pos == start {
			limit = 1
		} else if pos-start < probeBlocks*chunkSize {
			limit = min(limit, parallel)
		}
		// Reserve a second group of nearby ranges. As soon as a worker finishes
		// it can start the next queued range, even when an earlier one is slow.
		// The scheduler separately enforces the shared concurrent request limit.
		if p.mode == "pipeline" && pos-start >= probeBlocks*chunkSize {
			limit = min(2*limit, int(aheadLimit/chunkSize/span))
		}
		for int64(len(window)) <= int64(limit-1)*span && next <= end/chunkSize {
			blocks := s.acquire(next, min(next+span-1, end/chunkSize))
			window = append(window, blocks...)
			next += int64(len(blocks))
		}
		b := window[0]
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-b.done:
		case <-grace.C:
			first = false
			continue
		case <-p.changed:
			p = s.profile()
			tick.Reset(2 * time.Second)
			continue
		case <-tick.C:
			p.sample(s, pos-start)
			continue
		}
		if r.Context().Err() != nil || s.ctx.Err() != nil {
			return
		}
		if b.err != nil {
			s.mu.Lock()
			s.lastError = b.err.Error()
			s.mu.Unlock()
			// After the first write the advertised length makes truncation
			// detectable. Never insert a text error into the media bytes.
			if pos == start {
				http.Error(w, b.err.Error(), http.StatusBadGateway)
			}
			return
		}
		if pos == start {
			s.mu.Lock()
			s.lastError = ""
			s.mu.Unlock()
			headers()
		}
		offset := pos % chunkSize
		count := min(end-pos+1, int64(len(b.data))-offset)
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Minute))
		if _, err := w.Write(b.data[offset : offset+count]); err != nil {
			return
		}
		s.delivered.Add(count)
		pos += count
		if pos-start >= probeBlocks*chunkSize && pos-start-count < probeBlocks*chunkSize {
			p.onProbe(s)
		}
		window[0] = nil // publish already released its pending references.
		window = window[1:]
	}
}
