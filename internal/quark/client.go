// Package quark provides a read-only client for Quark share pages. Only a
// confirmed login can persist. Share grants and media URLs stay in memory.
package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	drive = "https://drive-pc.quark.cn/1/clouddrive/"
	pan   = "https://pan.quark.cn"
	// Name this client explicitly and declare the Windows drive API dialect.
	// The download request and the signed media requests must agree.
	desktopAPI = "2.5.56"
	userAgent  = "QPlay/2.0.2 (Windows NT 10.0; Win64; x64; compatible; quark-cloud-drive/" + desktopAPI + ")"
)

var (
	ErrLogin     = errors.New("播放原文件需要登录夸克网盘，请使用夸克 App 扫码登录")
	ErrPasscode  = errors.New("此分享需要有效的提取码，请检查后重试")
	ErrSizeLimit = errors.New("夸克限制了此通道可读取的文件大小（23018）。若已下载，请点击「打开本地原片」")
	errFormat    = errors.New("夸克返回了无法识别的数据，请稍后重试")
	errChanged   = errors.New("登录状态已经变化，请重试")
	errMissing   = errors.New("找不到本次分享中的文件，请重新解析链接")
)

type Client struct {
	mu           sync.RWMutex
	active       *session
	pending      *login
	entries      map[string]record
	vault        sessionVault
	verification *sessionCheck
	loginNotice  string
	lastSaved    [32]byte
	// Serialize changes to the pending QR code without blocking media requests.
	loginMu   sync.Mutex
	transport http.RoundTripper
}

type session struct {
	http     *http.Client
	jar      *loginJar
	loggedIn bool // guarded by Client.mu
}

func newSession(rt http.RoundTripper) *session {
	jar := newLoginJar()
	return &session{jar: jar, http: &http.Client{
		Jar: jar, Transport: rt, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func New() *Client { return newClient(http.DefaultTransport) }
func newClient(rt http.RoundTripper) *Client {
	return &Client{active: newSession(rt), entries: make(map[string]record), transport: rt}
}

func (c *Client) LoggedIn() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.active.loggedIn
}

// Never pass upstream response bodies, signed URLs, cookie values or raw network
// errors back to the user interface.
type response struct {
	Status   int             `json:"status"`
	Code     json.RawMessage `json:"code"`
	Message  string          `json:"message"`
	Success  bool            `json:"success"`
	Data     json.RawMessage `json:"data"`
	Metadata struct {
		Total int `json:"_total"`
	} `json:"metadata"`
	httpStatus int
}

func (r response) check() error {
	code, err := strconv.Atoi(strings.Trim(string(r.Code), "\""))
	if code == 23018 {
		return ErrSizeLimit
	}
	if r.httpStatus == http.StatusUnauthorized || code == 31001 {
		return ErrLogin
	}
	if r.httpStatus == http.StatusTooManyRequests {
		return errors.New("访问过于频繁，请稍后再试")
	}
	if r.httpStatus == http.StatusOK && err == nil && code == 0 && (r.Status == 200 || r.Status == 0) {
		return nil
	}
	switch {
	case code == 41004 || code == 41006 || strings.Contains(r.Message, "提取码") || strings.Contains(strings.ToLower(r.Message), "passcode"):
		return ErrPasscode
	case strings.Contains(r.Message, "取消") || strings.Contains(r.Message, "过期") || strings.Contains(r.Message, "失效"):
		return errors.New("分享已过期或被取消，请检查链接")
	case r.httpStatus == 403:
		return errors.New("夸克未授予此次访问权限，请检查账号和分享状态")
	case err != nil:
		return errFormat
	default:
		return fmt.Errorf("夸克未能处理请求（%d），请检查分享状态和账号权限", code)
	}
}

func headers() http.Header {
	h := make(http.Header)
	h.Set("User-Agent", userAgent)
	h.Set("Referer", pan+"/")
	h.Set("Origin", pan)
	return h
}

func pc() url.Values {
	return url.Values{"pr": {"ucpro"}, "fr": {"pc"}, "uc_param_str": {""}}
}

// request only receives fixed API endpoints. The untrusted input from the
// share page is always encoded separately in query parameters or JSON.
func (s *session) request(ctx context.Context, endpoint string, params url.Values, data any) (response, error) {
	var out response
	method := http.MethodGet
	var body io.Reader
	if data != nil {
		method = http.MethodPost
		b, err := json.Marshal(data)
		if err != nil {
			return out, errFormat
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint+"?"+params.Encode(), body)
	if err != nil {
		return out, errors.New("无法创建夸克请求")
	}
	req.Header = headers()
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, errors.New("无法连接夸克网盘，请检查网络后重试")
	}
	defer resp.Body.Close()
	out.httpStatus = resp.StatusCode
	if resp.StatusCode == 302 && endpoint == pan+"/account/info" && params.Get("st") != "" {
		// The ticket exchange can return a redirect with a new session cookie.
		// Do not follow the Location. Login is verified separately.
		return out, nil
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		if resp.StatusCode == http.StatusUnauthorized {
			return out, ErrLogin
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return out, errors.New("访问过于频繁，请稍后再试")
		}
		if resp.StatusCode != http.StatusOK {
			return out, fmt.Errorf("夸克服务暂时不可用（HTTP %d）", resp.StatusCode)
		}
		return out, errFormat
	}
	return out, nil
}
