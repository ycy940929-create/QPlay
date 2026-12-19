package stream

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const sharedBytesPerSecond = 280_000

// Individual requests pay their own 80 ms RTT, but all response bodies
// draw from one shared link. Each packet reserves a slot on its timeline.
type sharedRateCDN struct {
	size         int64
	mu           sync.Mutex
	freeAt       time.Time
	active, peak int
	ranges       [][2]int64
}

func (c *sharedRateCDN) RoundTrip(r *http.Request) (*http.Response, error) {
	start, end, ok := parseRange(r.Header.Get("Range"), c.size)
	if !ok || r.Header.Get("Range") == "" {
		return nil, errors.New("expected a valid upstream range")
	}
	c.mu.Lock()
	c.ranges = append(c.ranges, [2]int64{start, end})
	c.active++
	c.peak = max(c.peak, c.active)
	c.mu.Unlock()
	time.Sleep(80 * time.Millisecond)
	return partial(start, end, c.size, &sharedBody{cdn: c, ctx: r.Context(), left: end - start + 1}), nil
}

type sharedBody struct {
	cdn  *sharedRateCDN
	ctx  context.Context
	left int64
}

func (b *sharedBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	n := min(b.left, int64(len(p)), 8<<10)
	c := b.cdn
	c.mu.Lock()
	if now := time.Now(); c.freeAt.Before(now) {
		c.freeAt = now
	}
	c.freeAt = c.freeAt.Add(time.Duration(n) * time.Second / sharedBytesPerSecond)
	wait := time.Until(c.freeAt)
	c.mu.Unlock()
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	case <-time.After(wait):
	}
	clear(p[:n])
	b.left -= n
	return int(n), nil
}

func (b *sharedBody) Close() error {
	b.cdn.mu.Lock()
	b.cdn.active--
	b.cdn.mu.Unlock()
	return nil
}

func TestSharedBandwidthPlayback(t *testing.T) {
	// Leave enough data for 128 outstanding 64 KiB requests even after
	// 25 s of tuning, with a short final block to exercise EOF handling.
	const size = 15<<20 + 12345
	for _, mode := range []string{"auto", "pipeline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cdn := &sharedRateCDN{size: size}
				s := NewWithTransport(size, signed, cdn)
				defer s.Close()
				s.SetTargetRate(2_000_000) // much higher than the aggregate capacity
				s.SetMode(mode)
				if got := s.profile().mode; got != mode {
					t.Fatalf("mode %s was not applied, got %s", mode, got)
				}
				w := &playbackSink{ResponseRecorder: httptest.NewRecorder()}
				start := time.Now()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/movie", nil))
				elapsed := time.Since(start)
				synctest.Wait()
				rate := float64(w.total) / elapsed.Seconds()
				firstMiB := w.oneMiB.Sub(start)
				finalLimit := s.profile().limit
				t.Logf("mean=%.0f B/s peak=%d final-limit=%d 1MiB=%v elapsed=%v requests=%d", rate, cdn.peak, finalLimit, firstMiB, elapsed, len(cdn.ranges))
				st := s.Stats()
				if w.Code != http.StatusOK || w.total != size || st.Delivered != size || st.Bytes != size || cdn.active != 0 {
					t.Fatalf("status=%d delivered=%d stats=%+v still open=%d", w.Code, w.total, st, cdn.active)
				}
				// The scheduler may issue ranges out of order, but each byte must
				// have been requested once, without holes or overlapping retries.
				slices.SortFunc(cdn.ranges, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
				var next int64
				for _, span := range cdn.ranges {
					if span[0] != next {
						t.Fatalf("expected offset %d, got %v", next, span)
					}
					next = span[1] + 1
				}
				if next != size {
					t.Fatalf("requested %d bytes, want %d", next, size)
				}
				if cdn.peak > 32 || finalLimit > 16 {
					t.Fatalf("unproductive concurrency on a shared link: peak=%d final limit=%d", cdn.peak, finalLimit)
				}
				if rate > sharedBytesPerSecond || rate < 0.80*sharedBytesPerSecond || w.oneMiB.IsZero() || firstMiB > 8*time.Second {
					t.Fatalf("unexpected shared-link rate %.0f B/s or first MiB latency %v", rate, firstMiB)
				}
			})
		})
	}
}
