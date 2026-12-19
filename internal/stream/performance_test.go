package stream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Run the real handler and scheduler on a virtual clock. Only the wire is
// simulated: each Range costs one round trip plus a delay per cache block.
type simulatedCDN struct {
	size                int64
	rtt, delay          time.Duration
	active, peak, calls atomic.Int64
}

func (cdn *simulatedCDN) RoundTrip(r *http.Request) (*http.Response, error) {
	start, end, ok := parseRange(r.Header.Get("Range"), cdn.size)
	if !ok || end-start+1 > rangeBlocks*chunkSize {
		panic("invalid upstream range")
	}
	cdn.calls.Add(1)
	n := cdn.active.Add(1)
	for p := cdn.peak.Load(); p < n && !cdn.peak.CompareAndSwap(p, n); p = cdn.peak.Load() {
	}
	time.Sleep(cdn.rtt)
	body := &pacedBody{cdn: cdn, ctx: r.Context(), left: end - start + 1}
	return partial(start, end, cdn.size, body), nil
}

func partial(start, end, size int64, body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode: 206, Body: body, ContentLength: end - start + 1,
		Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start, end, size)}},
	}
}

type pacedBody struct {
	cdn  *simulatedCDN
	ctx  context.Context
	left int64
}

func (p *pacedBody) Read(buf []byte) (int, error) {
	if p.left == 0 {
		return 0, io.EOF
	}
	select {
	case <-p.ctx.Done():
		return 0, p.ctx.Err()
	case <-time.After(p.cdn.delay):
	}
	n := min(int64(len(buf)), p.left)
	p.left -= n
	clear(buf[:n])
	return int(n), nil
}

func (p *pacedBody) Close() error {
	p.cdn.active.Add(-1)
	return nil
}

type playbackSink struct {
	*httptest.ResponseRecorder
	first, oneMiB, fourMiB time.Time
	total                  int64
}

func (w *playbackSink) Write(buf []byte) (int, error) {
	if w.total == 0 {
		w.first = time.Now()
	}
	w.total += int64(len(buf))
	if w.total == 1<<20 {
		w.oneMiB = time.Now()
	}
	if w.total == 4<<20 {
		w.fourMiB = time.Now()
	}
	return len(buf), nil
}

func TestSimulatedPlayback(t *testing.T) {
	for _, tc := range []struct {
		name         string
		size         int64
		rtt, delay   time.Duration
		target, peak int64
		maxTime      time.Duration
	}{
		// At four 128 KiB requests per RTT, 16 MiB used to require 3.2 s.
		{"high_RTT", 16 << 20, 100 * time.Millisecond, 0, 1 << 20, parallel, 1200 * time.Millisecond},
		{"slow_lanes", 32 << 20, 100 * time.Millisecond, 500 * time.Millisecond, 1300000, maxParallel, 38 * time.Second},
		{"small_target", 2 << 20, 100 * time.Millisecond, 500 * time.Millisecond, 128 << 10, parallel, 11 * time.Second},
		// Each individual read is healthy, though the whole request takes 40 s.
		{"slow_progress", 128 << 10, 100 * time.Millisecond, 10 * time.Second, 0, 1, 41 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cdn := &simulatedCDN{size: tc.size, rtt: tc.rtt, delay: tc.delay}
				s := NewWithTransport(tc.size, signed, cdn)
				defer s.Close()
				s.SetTargetRate(tc.target)
				if tc.name == "slow_progress" {
					s.SetMode("steady")
				}
				w := &playbackSink{ResponseRecorder: httptest.NewRecorder()}
				start := time.Now()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/movie", nil))
				elapsed := time.Since(start)
				first := w.first.Sub(start)
				if tc.size >= 4<<20 {
					t.Logf("1MiB=%s 4MiB=%s", w.oneMiB.Sub(start), w.fourMiB.Sub(start))
				}
				t.Logf("first=%s duration=%s rate=%.2f MiB/s calls=%d peak=%d", first, elapsed, float64(w.total)/(1<<20)/elapsed.Seconds(), cdn.calls.Load(), cdn.peak.Load())
				if w.Code != 200 || w.total != tc.size || first != tc.rtt+tc.delay || elapsed > tc.maxTime || cdn.peak.Load() != tc.peak {
					t.Fatalf("code=%d bytes=%d stats=%+v", w.Code, w.total, s.Stats())
				}
				if tc.name == "slow_lanes" && (w.oneMiB.Sub(start) > 5*time.Second || w.fourMiB.Sub(start) > 9*time.Second) {
					t.Fatal("too much initial data stuck behind a slow leading range")
				}
				if tc.name == "high_RTT" && cdn.calls.Load() > 36 {
					t.Fatal("sequential requests were not coalesced")
				}
			})
		})
	}
}

type stalledBody struct {
	io.Reader
	ctx context.Context
}

func (p stalledBody) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	if err == io.EOF {
		<-p.ctx.Done()
		return n, p.ctx.Err()
	}
	return n, err
}

func TestInterruptedRangeResumesAtFirstMissingByte(t *testing.T) {
	const size = 3*chunkSize + 2701
	const cut = chunkSize + 913
	file := make([]byte, size)
	for i := range file {
		file[i] = byte(i % 251)
	}
	for _, stall := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			rt := transport(func(r *http.Request) (*http.Response, error) {
				start, end, ok := parseRange(r.Header.Get("Range"), size)
				n := calls.Add(1)
				if !ok || end != size-1 || n == 1 && start != 0 || n > 1 && start != cut {
					t.Errorf("request %d used interval %d-%d", n, start, end)
				}
				var body io.Reader = bytes.NewReader(file[start:])
				switch n {
				case 1:
					body = bytes.NewReader(file[:cut])
					if stall {
						body = stalledBody{body, r.Context()}
					}
				case 2:
					return &http.Response{StatusCode: 403, Body: http.NoBody}, nil
				}
				return partial(start, end, size, io.NopCloser(body)), nil
			})
			s := NewWithTransport(size, signed, rt)
			s.SetMode("steady")
			defer s.Close()
			w := request(s, "GET", "")
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), file) || calls.Load() != 3 || s.Stats().Bytes != size || s.Stats().Cached != size {
				t.Fatalf("stall=%t code=%d bytes=%d calls=%d stats=%+v", stall, w.Code, w.Body.Len(), calls.Load(), s.Stats())
			}
		})
	}
}

// Simulate a second player connection probing the same stream, then seeking
// away. This must cancel its queued ranges without dropping the shared prefix.
func TestSeekCancelsOnlyUnsharedRanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 8 << 20
		cdn := &simulatedCDN{size: size, delay: time.Second}
		s := NewWithTransport(size, signed, cdn)
		defer s.Close()
		first := httptest.NewRequest("GET", "/movie", nil)
		first.Header.Set("Range", "bytes=0-32767")
		firstResult := httptest.NewRecorder()
		go s.ServeHTTP(firstResult, first)
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/movie", nil))
		synctest.Wait()
		if cdn.active.Load() != 1 {
			t.Fatal("the first range must be scheduled first")
		}
		time.Sleep(150 * time.Millisecond)
		synctest.Wait()
		if cdn.active.Load() != parallel {
			t.Fatalf("expected %d active, got %d", parallel, cdn.active.Load())
		}
		// A simultaneous seek to an unrelated position has to queue.
		seek := httptest.NewRequestWithContext(ctx, "GET", "/movie", nil)
		seek.Header.Set("Range", "bytes=4194304-")
		go s.ServeHTTP(httptest.NewRecorder(), seek)
		synctest.Wait()
		if len(s.queue) == 0 {
			t.Fatal("expected the seek to queue")
		}
		cancel()
		synctest.Wait()
		if len(s.queue) != 0 || len(s.blocks) != 1 || cdn.active.Load() != 1 {
			t.Fatalf("queued=%d blocks=%d active=%d", len(s.queue), len(s.blocks), cdn.active.Load())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if firstResult.Code != 206 || firstResult.Body.Len() != chunkSize || s.Stats().Cached != chunkSize {
			t.Fatalf("code=%d stats=%+v", firstResult.Code, s.Stats())
		}
	})
}

func TestDenialStopsNewUpstreamRequests(t *testing.T) {
	for _, code := range []int{403, 429} {
		var calls atomic.Int32
		s := NewWithTransport(4<<20, signed, transport(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{StatusCode: code, Body: http.NoBody}, nil
		}))
		first := request(s, "GET", "bytes=0-7")
		second := request(s, "GET", "bytes=32768-65535")
		s.Close()
		if first.Code != 502 || second.Code != 502 || calls.Load() != map[int]int32{403: 2, 429: 1}[code] || !s.frozen {
			t.Fatalf("HTTP %d: first=%d second=%d calls=%d", code, first.Code, second.Code, calls.Load())
		}
	}
}

func TestChunkedRangeMustEndAtExpectedOffset(t *testing.T) {
	const size = 2 * chunkSize
	s := NewWithTransport(size, signed, transport(func(*http.Request) (*http.Response, error) {
		resp := partial(0, size-1, size, io.NopCloser(bytes.NewReader(make([]byte, size+1))))
		resp.ContentLength = -1
		return resp, nil
	}))
	defer s.Close()
	w := request(s, "GET", "")
	if w.Code != 502 || s.Stats().Cached != 0 || s.Stats().LastError != errRange.Error() {
		t.Fatalf("code=%d stats=%+v", w.Code, s.Stats())
	}
}

func TestHotModeSwitchDoesNotRedownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 8 << 20
		cdn := &simulatedCDN{size: size, rtt: 100 * time.Millisecond, delay: 500 * time.Millisecond}
		s := NewWithTransport(size, signed, cdn)
		defer s.Close()
		s.SetMode("short")
		s.SetMode("unknown")
		s.SetTargetRate(2 << 20)
		w := &playbackSink{ResponseRecorder: httptest.NewRecorder()}
		go s.ServeHTTP(w, httptest.NewRequest("GET", "/movie", nil))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if st := s.Stats(); st.Active <= parallel || st.Active > maxParallel || st.Span != 64<<10 {
			t.Fatalf("short: %+v", st)
		}
		s.SetMode("steady")
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if st := s.Stats(); st.Active == 0 || st.Active > 8 || st.Span != 128<<10 {
			t.Fatalf("steady: %+v", st)
		}
		s.SetMode("auto")
		time.Sleep(40 * time.Second)
		synctest.Wait()
		if st := s.Stats(); st.Active != 0 || st.Bytes != size || st.Cached != size || st.Span != 64<<10 || w.total != size {
			t.Fatalf("auto: delivered=%d stats=%+v", w.total, st)
		}
	})
}

func TestStopsExpansionOnFlatThroughput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewWithTransport(64<<20, signed, nil)
		defer s.Close()
		p := s.profile()
		for i, want := range []int{8, 8, 4, 4, 4} {
			time.Sleep(2 * time.Second)
			s.bytes.Add(512 << 10)
			p.sample(s, s.bytes.Load())
			if p.limit != want || s.Stats().Span != 64<<10 {
				t.Fatalf("step %d: got %d, want %d", i, p.limit, want)
			}
		}
	})
}

// Long, individually slow transfers benefit from more independent workers.
// The shared-link case in sharedrate_test.go must instead stop expanding.
func TestPipelineSlowWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 64 << 20
		cdn := &simulatedCDN{size: size, rtt: 100 * time.Millisecond, delay: 2500 * time.Millisecond}
		s := NewWithTransport(size, signed, cdn)
		defer s.Close()
		s.SetTargetRate(1_310_000)
		s.SetMode("pipeline")
		w := &playbackSink{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		s.ServeHTTP(w, httptest.NewRequest("GET", "/movie", nil))
		synctest.Wait()
		elapsed := time.Since(start)
		t.Logf("elapsed=%s rate=%.0f B/s peak=%d", elapsed, size/elapsed.Seconds(), cdn.peak.Load())
		st := s.Stats()
		if w.Code != 200 || w.total != size || st.Delivered != size || st.Bytes != size || cdn.active.Load() != 0 || cdn.peak.Load() > pipelineLimit || elapsed > 85*time.Second {
			t.Fatalf("status=%d delivered=%d stats=%+v", w.Code, w.total, st)
		}
	})
}
