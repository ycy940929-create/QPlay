package stream

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

// Isolate the benefit of scheduling more than one round of work. Give both
// modes exactly eight workers and identical 64 KiB ranges. Every 19th range
// takes four times as long, so completed later ranges can block the window.
func TestPipelineDelayedRanges(t *testing.T) {
	const size = 32 << 20
	var baseline time.Duration
	for _, mode := range []string{"short", "pipeline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cdn := &simulatedCDN{size: size, rtt: 100 * time.Millisecond, delay: 700 * time.Millisecond}
				s := NewWithTransport(size, signed, transport(func(r *http.Request) (*http.Response, error) {
					start, _, _ := parseRange(r.Header.Get("Range"), size)
					if start > 0 && start/(64<<10)%19 == 0 {
						time.Sleep(4500 * time.Millisecond)
					}
					return cdn.RoundTrip(r)
				}))
				defer s.Close()
				s.SetMode(mode)
				s.SetTargetRate(1) // Keep the common initial limit throughout the read.
				s.mu.Lock()
				s.limit = 8
				s.mu.Unlock()
				w := &playbackSink{ResponseRecorder: httptest.NewRecorder()}
				now := time.Now()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/movie", nil))
				synctest.Wait()
				elapsed := time.Since(now)
				st := s.Stats()
				t.Logf("elapsed=%s rate=%.0f B/s peak=%d", elapsed, size/elapsed.Seconds(), cdn.peak.Load())
				if w.Code != 200 || w.total != size || st.Delivered != size || st.Bytes != size || cdn.calls.Load() != size/(64<<10) || cdn.peak.Load() != 8 || cdn.active.Load() != 0 {
					t.Fatalf("status=%d delivered=%d stats=%+v", w.Code, w.total, st)
				}
				if mode == "short" {
					baseline = elapsed
				} else if baseline > 0 && elapsed >= baseline {
					t.Fatalf("pipeline %s did not improve on %s", elapsed, baseline)
				}
			})
		})
	}
}
