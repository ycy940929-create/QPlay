package stream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestDownloadReadsExactRangesAndReusesPool(t *testing.T) {
	const size = 257 << 10
	file := make([]byte, size)
	for i := range file {
		file[i] = byte(i % 239)
	}
	var count atomic.Int32
	var ports sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ports.Store(r.RemoteAddr, true)
		count.Add(1)
		if r.Header.Get("Cookie") != "private" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("missing media request headers")
		}
		http.ServeContent(w, r, "film.mkv", time.Time{}, bytes.NewReader(file))
	}))
	defer server.Close()
	s := NewDownload(size, signed)
	defer s.Close()
	pool := s.client.Transport.(*http.Transport)
	if pool.MaxConnsPerHost != downloadLimit || pool.MaxIdleConnsPerHost != downloadLimit || pool.MaxIdleConns < downloadLimit || !pool.Protocols.HTTP1() || pool.Protocols.HTTP2() {
		t.Fatal("download pool does not match the scheduler")
	}
	// Substitute the destination only after the signed URL policy ran.
	u, _ := url.Parse(server.URL)
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		q := r.Clone(r.Context())
		q.URL.Scheme, q.URL.Host = u.Scheme, u.Host
		return pool.RoundTrip(q)
	})
	defer pool.CloseIdleConnections()
	var read int64
	for _, span := range [][2]int64{{0, 17}, {17, 128 << 10}, {size - 31, 31}, {size, 0}} {
		start, n := span[0], span[1]
		out := make([]byte, n)
		if err := s.ReadRange(t.Context(), start, out); err != nil || !bytes.Equal(out, file[start:start+n]) {
			t.Fatalf("start %d, length %d: %v", start, n, err)
		}
		read += n
	}
	for _, i := range []int64{-1, size - 1, size, 1<<63 - 1} {
		if err := s.ReadRange(t.Context(), i, make([]byte, 2)); err != errRange {
			t.Fatalf("invalid start %d: %v", i, err)
		}
	}
	connections := 0
	ports.Range(func(_, _ any) bool { connections++; return true })
	if st := s.Stats(); count.Load() != 3 || connections != 1 || st.Bytes != read || st.Cached != 0 || st.Active != 0 || st.Delivered != 0 || s.Blocked() != nil {
		t.Fatalf("calls=%d connections=%d stats=%+v", count.Load(), connections, st)
	}
}

func TestDownloadConcurrentRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const part = 1031
		const size = downloadLimit * part
		var resolves, old, newCalls atomic.Int32
		ready := make(chan struct{})
		rt := transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/1" {
				if old.Add(1) == downloadLimit {
					close(ready)
				}
				<-ready
				return &http.Response{StatusCode: 403, Body: http.NoBody}, nil
			}
			newCalls.Add(1)
			start, end, _ := parseRange(r.Header.Get("Range"), size)
			body := bytes.Repeat([]byte{byte(start / part)}, part)
			return partial(start, end, size, io.NopCloser(bytes.NewReader(body))), nil
		})
		s := NewWithTransport(size, func(context.Context) (string, http.Header, error) {
			return fmt.Sprintf("https://cdn.drive.quark.cn/%d", resolves.Add(1)), nil, nil
		}, rt)
		defer s.Close()
		var wg sync.WaitGroup
		for i := range downloadLimit {
			wg.Go(func() {
				out := make([]byte, part)
				if err := s.ReadRange(t.Context(), int64(i*part), out); err != nil || !bytes.Equal(out, bytes.Repeat([]byte{byte(i)}, part)) {
					t.Errorf("part %d: %v", i, err)
				}
			})
		}
		wg.Wait()
		if st := s.Stats(); resolves.Load() != 2 || newCalls.Load() != downloadLimit || st.Bytes != size || st.Cached != 0 || st.Active != 0 || s.Blocked() != nil {
			t.Fatalf("resolves=%d renewed=%d stats=%+v", resolves.Load(), newCalls.Load(), st)
		}
	})
}

func TestDownloadIdleResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const start = 1<<34 + 713
		const cut = 1273
		const size = start + 262144
		expected := make([]byte, size-start)
		for i := range expected {
			expected[i] = byte(i % 251)
		}
		attempt := 0
		rt := transport(func(r *http.Request) (*http.Response, error) {
			offset, end, ok := parseRange(r.Header.Get("Range"), size)
			attempt++
			if !ok || end != size-1 || attempt == 1 && offset != start || attempt > 1 && offset != start+cut {
				t.Fatalf("request %d: %d-%d", attempt, offset, end)
			}
			var body io.Reader = bytes.NewReader(expected[cut:])
			if attempt == 1 {
				body = stalledBody{bytes.NewReader(expected[:cut]), r.Context()}
			}
			return partial(offset, end, size, io.NopCloser(body)), nil
		})
		s := NewWithTransport(size, signed, rt)
		defer s.Close()
		buf := make([]byte, len(expected))
		if err := s.ReadRange(t.Context(), start, buf); err != nil || !bytes.Equal(buf, expected) || attempt != 2 || s.Stats().Bytes != int64(len(buf)) {
			t.Fatalf("attempts=%d err=%v stats=%+v", attempt, err, s.Stats())
		}
	})
}

func TestDownloadTerminalErrorsStopOtherWorkers(t *testing.T) {
	for _, tc := range []struct {
		code  int
		want  error
		calls int32
	}{
		{401, errDenied, 2}, {403, errDenied, 2}, {412, errPrecondition, 2}, {429, errBusy, 1}, {206, errRange, 1},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				ready := make(chan struct{})
				s := NewWithTransport(8, signed, transport(func(r *http.Request) (*http.Response, error) {
					if r.Header.Get("Range") == "bytes=0-3" {
						close(ready)
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					calls.Add(1)
					return &http.Response{StatusCode: tc.code, Body: http.NoBody}, nil
				}))
				worker := make(chan error, 1)
				go func() { worker <- s.ReadRange(t.Context(), 0, make([]byte, 4)) }()
				<-ready
				for range 2 {
					if err := s.ReadRange(t.Context(), 4, make([]byte, 4)); err != tc.want {
						t.Fatalf("got %v, want %v", err, tc.want)
					}
				}
				if err := <-worker; err != tc.want {
					t.Fatalf("other worker: %v", err)
				}
				s.Close()
				if calls.Load() != tc.calls || s.Blocked() != tc.want || s.Stats().LastError != tc.want.Error() {
					t.Fatalf("calls=%d blocked=%v stats=%+v", calls.Load(), s.Blocked(), s.Stats())
				}
			})
		})
	}
}

func TestDownloadCloseOrContextStopsRead(t *testing.T) {
	for _, closeStream := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ready := make(chan struct{})
			s := NewWithTransport(8, signed, transport(func(r *http.Request) (*http.Response, error) {
				close(ready)
				<-r.Context().Done()
				return nil, r.Context().Err()
			}))
			defer s.Close()
			worker := make(chan error, 1)
			go func() { worker <- s.ReadRange(ctx, 0, make([]byte, 8)) }()
			<-ready
			if closeStream {
				s.Close()
			} else {
				cancel()
			}
			if err := <-worker; err != context.Canceled || s.Blocked() != nil || s.Stats().Active != 0 {
				t.Fatalf("close=%v err=%v stats=%+v", closeStream, err, s.Stats())
			}
		})
	}
}

func TestDownloadRamp(t *testing.T) {
	for _, saturation := range []int{4, 16, 128, 192, 256} {
		r := NewRamp()
		r.Sample(-time.Second, 123)
		r.Sample(time.Second, -1)
		r.Sample(8*time.Second, 0)
		if r.Limit() != 4 {
			t.Fatal("expanded without a baseline")
		}
		peak := r.Limit()
		for range 80 {
			old := r.Limit()
			r.Sample(2*time.Second, int64(min(saturation, old))*24_000)
			if r.Limit() > 2*old || r.Limit() > downloadLimit {
				t.Fatalf("limit jumped from %d to %d", old, r.Limit())
			}
			peak = max(peak, r.Limit())
		}
		want := max(16, saturation)
		if r.Limit() != want || peak > min(want*2, want+32) {
			t.Errorf("saturation=%d limit=%d peak=%d", saturation, r.Limit(), peak)
		}
	}
}

func TestDownloadRampEarlyPlateauAndTemporaryDip(t *testing.T) {
	r := NewRamp()
	for _, want := range []int{8, 16, 16, 32} {
		r.Sample(2*time.Second, 480_000)
		if r.Limit() != want {
			t.Fatalf("early plateau: want %d, got %d", want, r.Limit())
		}
	}
	r.Sample(4*time.Second, 900_000)
	if r.Limit() != 32 {
		t.Fatal("one weak sample should not terminate the trial")
	}
	r.Sample(4*time.Second, 1_600_000)
	if r.Limit() != 64 {
		t.Fatal("did not resume growth after recovering")
	}
}
