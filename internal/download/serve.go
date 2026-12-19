package download

import (
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type reader struct {
	task *Task
	ctx  context.Context
	last int
}

// Serve only ranges whose presence has been validated. In particular, a
// sparse file's apparent size is never a signal that the video is ready.
func (r *reader) ReadAt(p []byte, offset int64) (int, error) {
	t := r.task
	if offset < 0 || offset >= t.rec.Entry.Size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	n := 0
	for n < len(p) && offset < t.rec.Entry.Size {
		i := int(offset / Block)
		span := min(len(p)-n, t.length(i)-int(offset%Block))
		if err := r.readBlock(i, offset, p[n:n+span]); err != nil {
			return n, err
		}
		offset += int64(span)
		n += span
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (r *reader) readBlock(i int, off int64, b []byte) error {
	t := r.task
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.has(i) && (r.last < 0 || i < r.last || i > r.last+1) {
		t.cursor = i
	}
	r.last = i
	t.urgent[i]++
	defer func() {
		t.urgent[i]--
		if t.urgent[i] == 0 {
			delete(t.urgent, i)
		}
	}()
	for {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		if t.removed {
			return errMismatch
		}
		if t.has(i) && !(t.verify && t.state == Running) {
			break
		}
		if t.state == Failed || t.state == Complete {
			return errMismatch
		}
		select {
		case t.kick <- struct{}{}:
		default:
		}
		changed := t.changed
		t.mu.Unlock()
		select {
		case <-r.ctx.Done():
		case <-changed:
		}
		t.mu.Lock()
	}
	f := t.file
	if f == nil {
		var err error
		f, err = os.Open(t.path())
		if err != nil {
			return errDisk
		}
		defer f.Close()
	}
	if t.verify {
		// While paused, keep previously cached portions playable. Recheck
		// the requested block in case the partial file was edited on disk.
		buf := make([]byte, t.length(i))
		if _, err := f.ReadAt(buf, int64(i)*Block); err != nil || crc32.Checksum(buf, crcTable) != binary.LittleEndian.Uint32(t.rec.Marks[5*i+1:]) {
			return errMismatch
		}
		copy(b, buf[off%Block:])
	} else if _, err := f.ReadAt(b, off); err != nil {
		return errDisk
	}
	t.delivered += int64(len(b))
	return nil
}
func (t *Task) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(405)
		return
	}
	if len(r.Header.Values("Range")) > 1 || strings.Contains(r.Header.Get("Range"), ",") {
		w.WriteHeader(416)
		return
	}
	source := io.NewSectionReader(&reader{task: t, ctx: r.Context(), last: -1}, 0, t.rec.Entry.Size)
	http.ServeContent(w, r, "", time.Time{}, source)
}
