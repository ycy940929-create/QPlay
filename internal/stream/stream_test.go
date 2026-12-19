package stream

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testURL = "https://test.drive.quark.cn/film?ticket=private"

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func signed(context.Context) (string, http.Header, error) {
	return testURL, http.Header{"Cookie": {"private"}}, nil
}

func TestMediaTransportNegotiatesHTTP1(t *testing.T) {
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Error("unexpected media protocol", r.Proto)
		}
		w.WriteHeader(206)
	}))
	ts.EnableHTTP2 = true
	ts.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	ts.StartTLS()
	defer ts.Close()
	s := New(1, signed)
	defer s.Close()
	tr := s.client.Transport.(*http.Transport)
	if tr.TLSClientConfig == nil {
		t.Fatal("missing TLS config")
	}
	tr.TLSClientConfig.RootCAs = ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	got, e := s.client.Get(ts.URL)
	if e != nil {
		t.Fatal(e)
	}
	defer got.Body.Close()
	if got.ProtoMajor != 1 || got.StatusCode != 206 || got.TLS.NegotiatedProtocol != "http/1.1" {
		t.Fatal("ALPN mismatch")
	}
}

// Exercise real HTTP clients over loopback while retaining all URL, header and
// redirect checks in the player. Only this fixture can replace the remote host.
func upstream(t *testing.T, h http.HandlerFunc) http.RoundTripper {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	return transport(func(r *http.Request) (*http.Response, error) {
		q := r.Clone(r.Context())
		q.URL.Scheme, q.URL.Host = u.Scheme, u.Host
		return ts.Client().Transport.RoundTrip(q)
	})
}

func request(s *Stream, method, span string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/movie.mkv", nil)
	if span != "" {
		r.Header.Set("Range", span)
	}
	s.ServeHTTP(w, r)
	return w
}

func TestRangeSyntax(t *testing.T) {
	for _, tt := range []struct {
		span             string
		size, start, end int64
		ok               bool
	}{
		{"", 123, 0, 122, true}, {"", 0, 0, -1, true},
		{"bytes=0-", 100, 0, 99, true}, {"bytes=5-5", 10, 5, 5, true},
		{"bytes=12-120", 100, 12, 99, true}, {"bytes=-7", 100, 93, 99, true},
		{"BYTES=-120", 100, 0, 99, true}, {"bytes=0-", 0, 0, 0, false},
		{"bytes=2-1", 100, 0, 0, false}, {"bytes=-0", 100, 0, 0, false},
		{"bytes=0-10,20-40", 100, 0, 0, false}, {"bytes=100-", 100, 0, 0, false},
		{"bytes=9223372036854775808-", 100, 0, 0, false}, {"bytes=2--", 100, 0, 0, false},
		{"items=0-1", 100, 0, 0, false}, {"bytes=-", 100, 0, 0, false},
	} {
		start, end, ok := parseRange(tt.span, tt.size)
		if ok != tt.ok || ok && (start != tt.start || end != tt.end) {
			t.Fatalf("range %q: got %d-%d ok=%v", tt.span, start, end, ok)
		}
	}
}

func TestMetadata(t *testing.T) {
	// Size > 4 GiB, like the real video. A HEAD request never needs a signed URL.
	s := New(7118923383, nil)
	for _, tt := range []struct {
		method, span string
		code         int
		length, cr   string
	}{
		{"HEAD", "", 200, "7118923383", ""},
		{"HEAD", "bytes=7118923380-", 206, "3", "bytes 7118923380-7118923382/7118923383"},
		{"GET", "bytes=7118923383-", 416, "", "bytes */7118923383"},
		{"POST", "", 405, "", ""},
	} {
		w := request(s, tt.method, tt.span)
		if w.Code != tt.code || w.Header().Get("Content-Length") != tt.length || w.Header().Get("Content-Range") != tt.cr || w.Body.Len() != 0 {
			t.Fatalf("headers: %d %v", w.Code, w.Header())
		}
	}
	s.Close()
	s.Close()
	if w := request(s, "GET", ""); w.Code != 410 {
		t.Fatalf("closed: %d", w.Code)
	}
}

func TestStreamSeekAndCache(t *testing.T) {
	file := make([]byte, chunkSize*7+31)
	for i := range file {
		file[i] = byte(i % 251)
	}
	var requests atomic.Int32
	rt := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Cookie") != "private" || r.Header.Get("X-Player") != "" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("player or credential headers were not isolated")
		}
		w.Header().Set("Set-Cookie", "cdn=private")
		http.ServeContent(w, r, "file.mkv", time.Time{}, bytes.NewReader(file))
	})
	s := NewWithTransport(int64(len(file)), signed, rt)
	defer s.Close()
	ts := httptest.NewServer(s)
	defer ts.Close()
	for _, part := range []struct {
		span             string
		code, start, end int
	}{
		{fmt.Sprintf("bytes=%d-%d", chunkSize-8, chunkSize+36), 206, chunkSize - 8, chunkSize + 37},
		{"bytes=-249", 206, len(file) - 249, len(file)},
		{"bytes=0-31", 206, 0, 32},
		{fmt.Sprintf("bytes=%d-", 3*chunkSize+241), 206, 3*chunkSize + 241, len(file)},
		{"", 200, 0, len(file)},
	} {
		req, err := http.NewRequest("GET", ts.URL+"/film.mkv", nil)
		if err != nil {
			t.Fatal(err)
		}
		if part.span != "" {
			req.Header.Set("Range", part.span)
		}
		req.Header.Set("Cookie", "untrusted")
		req.Header.Set("X-Player", "untrusted")
		res, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != part.code || !bytes.Equal(data, file[part.start:part.end]) || res.ContentLength != int64(len(data)) {
			t.Fatalf("span %q code=%d length=%d err=%v", part.span, res.StatusCode, len(data), err)
		}
		if res.Header.Get("Set-Cookie") != "" || res.Header.Get("Accept-Ranges") != "bytes" {
			t.Fatal("incorrect response headers")
		}
	}
	stats := s.Stats()
	if requests.Load() != 5 || stats.Cached != int64(len(file)) || stats.Bytes != stats.Cached || stats.LastError != "" {
		t.Fatalf("requests=%d stats=%+v", requests.Load(), stats)
	}
}

func TestRefreshOnceAndParallelLimit(t *testing.T) {
	file := make([]byte, chunkSize*probeBlocks*5)
	var resolves, old, active, peak atomic.Int32
	ready := make(chan struct{})
	rt := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); p < n; p = peak.Load() {
			if peak.CompareAndSwap(p, n) {
				break
			}
		}
		if r.URL.Path == "/1" {
			if old.Add(1) == parallel {
				close(ready)
			}
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
				t.Error("prefetch did not fill its window")
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "file.mkv", time.Time{}, bytes.NewReader(file))
	})
	s := NewWithTransport(int64(len(file)), func(ctx context.Context) (string, http.Header, error) {
		return fmt.Sprintf("https://media.drive.quark.cn/%d", resolves.Add(1)), nil, nil
	}, rt)
	defer s.Close()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			w := request(s, "GET", "bytes=0-")
			if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), file) {
				t.Errorf("response=%d size=%d", w.Code, w.Body.Len())
			}
		})
	}
	wg.Wait()
	if resolves.Load() != 2 || peak.Load() != parallel || old.Load() != parallel || s.Stats().Bytes != int64(len(file)) {
		t.Fatalf("renewals=%d peak=%d old=%d bytes=%d", resolves.Load(), peak.Load(), old.Load(), s.Stats().Bytes)
	}
}

func TestRejectBadChunksAndRedact(t *testing.T) {
	for _, code := range []int{200, 206, 302, 401, 403, 404, 412, 429} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var calls atomic.Int32
			rt := upstream(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Range", "bytes 5-7/8")
				w.Header().Set("Location", "https://outside.invalid/?private")
				w.Header().Set("Set-Cookie", "token=private")
				w.WriteHeader(code)
				_, _ = w.Write([]byte("private"))
			})
			s := NewWithTransport(1234, signed, rt)
			defer s.Close()
			w := request(s, "GET", "bytes=0-2")
			got := fmt.Sprint(w.Header(), w.Body.String(), s.Stats())
			if w.Code != 502 || strings.Contains(got, "private") || s.Stats().LastError == "" || s.Stats().Cached != 0 {
				t.Fatalf("unsafe response %d %s", w.Code, got)
			}
			want := int32(1)
			if code == 401 || code == 403 || code == 412 {
				want = 2
			}
			if calls.Load() != want {
				t.Fatalf("got %d requests, want %d", calls.Load(), want)
			}
		})
	}
}

func TestRejectNonCDN(t *testing.T) {
	for _, raw := range []string{"http://test.drive.quark.cn", "https://test.drive.quark.cn:1234", "https://test.drive.quark.cn.host.test", "https://guest@drive.quark.cn", "https://127.0.0.1", "https://evildrive.quark.cn"} {
		if allowed(raw) {
			t.Errorf("unexpected CDN: %s", raw)
		}
	}
	s := NewWithTransport(45, func(context.Context) (string, http.Header, error) {
		return "", nil, errors.New("https://secret.invalid/token")
	}, transport(func(*http.Request) (*http.Response, error) { panic("unexpected HTTP request") }))
	defer s.Close()
	w := request(s, "GET", "")
	if w.Code != 502 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("error not sanitized: %d", w.Code)
	}
}

func TestCancelDropsOutstandingReads(t *testing.T) {
	started, done := make(chan struct{}, parallel), make(chan struct{}, parallel)
	rt := transport(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		<-r.Context().Done()
		done <- struct{}{}
		return nil, r.Context().Err()
	})
	s := NewWithTransport(6*probeBlocks*chunkSize, signed, rt)
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/movie", nil)
	finished := make(chan struct{})
	go func() { defer close(finished); s.ServeHTTP(httptest.NewRecorder(), req) }()
	for range parallel {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("not started")
		}
	}
	cancel()
	for range parallel {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream not canceled")
		}
	}
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("handler leaked")
	}
	if stats := s.Stats(); stats.LastError != "" || stats.Cached != 0 {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestCacheBound(t *testing.T) {
	const size = cacheLimit + 2*chunkSize
	payload := make([]byte, chunkSize)
	rt := transport(func(r *http.Request) (*http.Response, error) {
		cr := "bytes " + strings.TrimPrefix(r.Header.Get("Range"), "bytes=") + "/" + strconv.Itoa(size)
		return &http.Response{StatusCode: 206, Body: io.NopCloser(bytes.NewReader(payload)), ContentLength: chunkSize, Header: http.Header{"Content-Range": {cr}}}, nil
	})
	s := NewWithTransport(size, signed, rt)
	for i := 0; i < size; i += chunkSize {
		w := request(s, "GET", fmt.Sprintf("bytes=%d-%d", i, i))
		if w.Code != 206 {
			t.Fatalf("response=%d", w.Code)
		}
	}
	if stats := s.Stats(); stats.Cached != cacheLimit || stats.Bytes != size {
		t.Fatalf("stats=%+v", stats)
	}
	s.Close()
	if s.Stats().Cached != 0 {
		t.Error("cache retained after close")
	}
}
