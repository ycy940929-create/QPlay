package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type source struct {
	url     string
	headers http.Header
}

var (
	errRenew        = errors.New("无法更新原片地址，请检查登录状态后重试")
	errDenied       = errors.New("原片读取被拒绝，请重新登录或检查分享权限")
	errPrecondition = errors.New("夸克未通过原片分段请求校验（HTTP 412），请重新解析分享")
	errRange        = errors.New("网盘返回的视频分段与请求不符，请重新解析分享")
	errShortRead    = errors.New("原片分段传输中断，未能读完整段，请检查网络后重试")
	errNetwork      = errors.New("原片节点连接中断或等待响应超时，请稍后重试")
	errBusy         = errors.New("网盘请求过于频繁，请稍后重试")
	errUnavailable  = errors.New("网盘暂时无法提供原片，请重新解析分享")
)

// The resolver is trusted application code. Player input is never a source URL.
func allowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "drive.quark.cn" || strings.HasSuffix(host, ".drive.quark.cn")
}

// Concurrent 403 responses invalidate only the credential they used. Readers
// arriving during renewal all share that operation, even if one of them seeks.
func (s *Stream) address(ctx context.Context, invalid *source) (*source, error) {
	for {
		s.mu.Lock()
		if ctx.Err() != nil || s.ctx.Err() != nil {
			s.mu.Unlock()
			return nil, context.Canceled
		}
		if a := s.current; a != nil && a != invalid {
			s.mu.Unlock()
			return a, nil
		}
		if time.Now().Before(s.retryAfter) {
			s.mu.Unlock()
			return nil, errRenew
		}
		if s.renewing == nil {
			s.current = nil
			s.renewing = make(chan struct{})
			go s.renew()
		}
		done := s.renewing
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
	}
}

func (s *Stream) renew() {
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	defer cancel()
	raw, headers, err := s.resolve(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && ctx.Err() == nil && allowed(raw) {
		s.current = &source{url: raw, headers: headers.Clone()}
	} else {
		s.retryAfter = time.Now().Add(2 * time.Second)
	}
	close(s.renewing)
	s.renewing = nil
}

// Accumulate each block independently so the LRU can evict it independently.
// start advances for every validated response byte, even across a short read.
type transfer struct {
	// Direct downloads write to the caller's remaining buffer. The online
	// player instead publishes verified blocks to the LRU as they arrive.
	dst             []byte
	blocks          []*block
	data            [][]byte
	start, end      int64
	next, delivered int
}

func (s *Stream) fetch(ctx context.Context, blocks []*block) error {
	x := &transfer{
		blocks: blocks, data: make([][]byte, len(blocks)),
		start: blocks[0].index * chunkSize,
		end:   min(s.size-1, blocks[len(blocks)-1].index*chunkSize+chunkSize-1),
	}
	return s.fetchRange(ctx, x)
}

func (s *Stream) fetchRange(ctx context.Context, x *transfer) error {
	a, err := s.address(ctx, nil)
	if err != nil {
		return err
	}
	refreshed, retried := false, false
	for {
		if blocked := s.Blocked(); blocked != nil {
			return blocked
		}
		err := s.readRange(ctx, a, x)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == errBusy || err == errDenied || err == errPrecondition {
			// Do not add load after a rate or permission denial. A stale
			// signature can still be refreshed once through the normal API.
			s.mu.Lock()
			s.frozen = true
			s.limit = parallel
			if s.blocked == nil && (err == errBusy || refreshed) {
				s.blocked = err
				s.schedule()
			}
			s.mu.Unlock()
		}
		switch {
		case (err == errDenied || err == errPrecondition) && !refreshed:
			refreshed = true
			a, err = s.address(ctx, a)
			if err != nil {
				return err
			}
		case (err == errNetwork || err == errShortRead) && !retried:
			retried = true
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		default:
			return err
		}
	}
}

func (s *Stream) readRange(parent context.Context, a *source, x *transfer) error {
	// Bound inactivity instead of total elapsed time. A slow but progressing
	// request can take longer than the initial response timeout.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	timer := time.AfterFunc(idleTimeout, cancel)
	defer timer.Stop()
	start, end := x.start, x.end
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return errUnavailable
	}
	if a.headers != nil {
		req.Header = a.headers.Clone()
	}
	req.Header.Del("Origin")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.client.Do(req)
	if err != nil {
		return errNetwork
	}
	defer resp.Body.Close()
	s.status.Store(int64(resp.StatusCode))

	// Reject redirects, partial data from the wrong offset, and transformed
	// representations. No upstream error, header or body is forwarded verbatim.
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return errDenied
	case http.StatusPreconditionFailed:
		return errPrecondition
	case http.StatusTooManyRequests:
		return errBusy
	case http.StatusPartialContent:
		want := fmt.Sprintf("bytes %d-%d/%d", start, end, s.size)
		if !strings.EqualFold(resp.Header.Get("Content-Range"), want) {
			return errRange
		}
	case http.StatusOK:
		if start != 0 || end != s.size-1 || resp.ContentLength != s.size || resp.Header.Get("Content-Range") != "" {
			return errRange
		}
	case 500, 502, 503, 504:
		return errNetwork
	default:
		return errUnavailable
	}
	length := end - start + 1
	if resp.ContentLength >= 0 && resp.ContentLength != length {
		return errRange
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return errRange
	}

	timer.Reset(idleTimeout)
	body := progressReader{s, resp.Body, timer}
	if len(x.dst) > 0 {
		n, err := io.ReadFull(body, x.dst)
		x.start += int64(n)
		x.dst = x.dst[n:]
		if err != nil {
			return errShortRead
		}
	}
	for x.next < len(x.blocks) {
		i := x.next
		if x.data[i] == nil {
			x.data[i] = make([]byte, min(chunkSize, end-x.start+1))
		}
		n, err := io.ReadFull(body, x.data[i][x.start%chunkSize:])
		x.start += int64(n)
		if err != nil {
			return errShortRead
		}
		x.next++
		// A chunked response needs the EOF check below before publication.
		if resp.ContentLength >= 0 {
			x.publishReady(s)
		}
	}
	if resp.ContentLength < 0 {
		var extra [1]byte
		n, err := resp.Body.Read(extra[:])
		if n != 0 || err != io.EOF {
			return errRange
		}
		x.publishReady(s)
	}
	return nil
}

func (x *transfer) publishReady(s *Stream) {
	for x.delivered < x.next {
		i := x.delivered
		s.publish(x.blocks[i], x.data[i])
		x.delivered++
	}
}

type progressReader struct {
	s     *Stream
	r     io.Reader
	timer *time.Timer
}

func (p progressReader) Read(b []byte) (int, error) {
	n, e := p.r.Read(b)
	if n > 0 {
		p.timer.Reset(idleTimeout)
		p.s.bytes.Add(int64(n))
	}
	return n, e
}
