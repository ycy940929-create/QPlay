package quark

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

type handler func(*http.Request) (*http.Response, error)

func (f handler) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string, cookies ...string) (*http.Response, error) {
	h := make(http.Header)
	for _, cookie := range cookies {
		h.Add("Set-Cookie", cookie)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestParseShare(t *testing.T) {
	for _, tc := range []struct{ raw, code, share, pass string }{
		{"我用夸克网盘分享了「演示」 https://pan.quark.cn/s/Ab1235 提取码：x2Cd。", "", "Ab1235", "x2Cd"},
		{"https://drive.quark.cn/s/Ab1235?pwd=abcd&x=1#list", "", "Ab1235", "abcd"},
		{"https://pan.quark.cn/s/Ab1235?passcode=abcd", "DCBA", "Ab1235", "DCBA"},
		{"https://pan.quark.cn/s/testid。", "", "testid", ""},
	} {
		s, p, err := parseShare(tc.raw, tc.code)
		if err != nil || s != tc.share || p != tc.pass {
			t.Fatal("valid share was not parsed correctly")
		}
	}
	for _, text := range []string{"https://pan.quark.cn.fake.example/s/Ab1235", "https://test/s/Ab1235", "file:///etc/passwd", "https://pan.quark.cn/s/testid?pwd=123456"} {
		if _, _, err := parseShare(text, ""); err == nil {
			t.Error("accepted invalid link or passcode")
		}
	}
}

const sample = "https://pan.quark.cn/s/example123"

func TestGuestLoginResolveAndRefresh(t *testing.T) {
	var poll, grants, downloads int
	c := newClient(handler(func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		switch req.URL.Path {
		case "/cas/ajax/getTokenForQrcodeLogin":
			if q.Get("request_id") == "" || q.Get("client_id") != "532" {
				t.Fatal("missing QR parameters")
			}
			return reply(200, `{"status":2000000,"data":{"members":{"token":"sample-qr"}}}`, "qr_session=example; Path=/; Secure")
		case "/cas/ajax/getServiceTicketByQrcodeToken":
			if q.Get("token") != "sample-qr" {
				t.Fatal("missing QR token")
			}
			if _, err := req.Cookie("qr_session"); err != nil {
				t.Fatal("QR cookie not retained")
			}
			poll++
			if poll == 1 {
				return reply(200, `{"status":50004001,"message":"Query result is empty"}`)
			}
			if poll == 2 {
				return reply(200, `{"status":50004001,"message":"已扫码，请确认"}`)
			}
			return reply(200, `{"status":2000000,"data":{"members":{"service_ticket":"sample-ticket"}}}`)
		case "/account/info":
			if q.Get("st") != "sample-ticket" {
				t.Fatal("wrong ticket")
			}
			return reply(200, `{"success":true,"code":"OK"}`, "login=test; Domain=.quark.cn; Path=/; Secure; HttpOnly", "private=pan-only; Path=/; Secure")
		case "/1/clouddrive/member":
			if _, err := req.Cookie("login"); err != nil {
				t.Fatal("ticket failed to start session")
			}
			return reply(200, `{"code":0,"status":200}`)
		case "/1/clouddrive/share/sharepage/token":
			grants++
			return reply(200, fmt.Sprintf(`{"status":200,"code":0,"data":{"stoken":"secret_grant%d"}}`, grants))
		case "/1/clouddrive/share/sharepage/detail":
			if q.Get("stoken") != fmt.Sprintf("secret_grant%d", grants) {
				t.Fatal("wrong grant")
			}
			if q.Get("pdir_fid") == "0" {
				return reply(200, `{"status":200,"code":0,"data":{"list":[{"fid":"dir1","file_name":"Folder","dir":true}]}}`)
			}
			if q.Get("pdir_fid") != "dir1" {
				t.Fatal("folder mismatch")
			}
			return reply(200, `{"status":200,"code":0,"data":{"list":[{"fid":"secret_id","file_name":"演示.mkv","dir":false,"size":7118923383,"video_width":1920,"video_height":804,"duration":8142,"share_fid_token":"secret_part"}]}}`)
		case "/1/clouddrive/file/download":
			downloads++
			if q.Get("sys") != "win32" || q.Get("ve") != desktopAPI || q.Has("entry") || !strings.HasPrefix(req.UserAgent(), "QPlay/") {
				t.Fatal("download missing Windows desktop parameters")
			}
			if _, err := req.Cookie("login"); err != nil {
				t.Fatal("no account session on download")
			}
			var in struct {
				Fids []string `json:"fids"`
				ST   string   `json:"stoken"`
				T    []string `json:"fids_token"`
			}
			if err := json.NewDecoder(req.Body).Decode(&in); err != nil || in.Fids[0] != "secret_id" || in.T[0] != "secret_part" || in.ST != fmt.Sprintf("secret_grant%d", grants) {
				t.Fatal("download request missing file authorization")
			}
			if downloads == 3 {
				return reply(401, `{"status":401,"code":31001,"message":"secret_grant"}`)
			}
			return reply(200, `{"status":200,"code":0,"data":[{"download_url":"https://media.drive.quark.cn/video/abc"}]}`, "media=test; Domain=.quark.cn; Path=/; Secure; HttpOnly")
		default:
			t.Fatalf("unexpected endpoint %s", req.URL.Path)
		}
		return nil, errFormat
	}))
	ctx := t.Context()
	dirs, err := c.List(ctx, sample, "", "")
	if err != nil || len(dirs) != 1 || !dirs[0].Dir {
		t.Fatal("folder listing", err)
	}
	rows, err := c.List(ctx, sample, "", dirs[0].ID)
	if err != nil || len(rows) != 1 || rows[0].Size != 7118923383 || rows[0].Height != 804 || rows[0].Duration != 8142 {
		t.Fatal("file listing", err)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "secret") {
		t.Fatal("share grant leaked")
	}
	id := rows[0].ID
	if _, _, err := c.Resolve(ctx, id); !errors.Is(err, ErrLogin) || downloads != 0 {
		t.Fatal("guest must sign in")
	}
	qr, err := c.StartLogin(ctx)
	png, decodeErr := base64.StdEncoding.DecodeString(strings.TrimPrefix(qr, "data:image/png;base64,"))
	if err != nil || decodeErr != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatal("QR image", err)
	}
	for _, want := range []string{"waiting", "scanned", "success"} {
		state, err := c.PollLogin(ctx)
		if state != want || err != nil {
			t.Fatal("poll", state, err)
		}
	}
	if !c.LoggedIn() {
		t.Fatal("login not established")
	}
	if _, _, err = c.Resolve(ctx, "other"); err == nil {
		t.Fatal("unknown entry accepted")
	}
	if _, _, err = c.Resolve(ctx, dirs[0].ID); err == nil {
		t.Fatal("directory accepted")
	}
	rawURL, h, err := c.Resolve(ctx, id)
	if err != nil || grants != 3 || rawURL != "https://media.drive.quark.cn/video/abc" {
		t.Fatal("fresh grant after login", err)
	}
	if h.Get("User-Agent") != userAgent || !strings.Contains(h.Get("Cookie"), "media=test") || strings.Contains(h.Get("Cookie"), "private=") || strings.Contains(h.Get("Cookie"), "qr_session") {
		t.Fatal("bad cookie scoping")
	}
	old := c.entries[id]
	old.created = time.Now().Add(-time.Hour)
	c.entries[id] = old
	if _, _, err = c.Resolve(ctx, id); err != nil || grants != 4 {
		t.Fatal("refresh", err)
	}
	if _, _, err = c.Resolve(ctx, id); !errors.Is(err, ErrLogin) || c.LoggedIn() {
		t.Fatal("expired login not detected")
	}
	c.Logout()
	if _, _, err = c.Resolve(ctx, id); !errors.Is(err, errMissing) {
		t.Fatal("logout retained old grants")
	}
}

func TestSizeLimitKeepsLogin(t *testing.T) {
	for _, code := range []string{"23018", `"23018"`} {
		c := newClient(handler(func(req *http.Request) (*http.Response, error) {
			return reply(401, `{"code":`+code+`,"message":"private"}`)
		}))
		c.active.loggedIn = true
		c.entries["1"] = record{grantInfo: grantInfo{grant: "example", created: time.Now()}, item: item{Token: "test", Size: 7118923383}}
		u, h, err := c.Resolve(t.Context(), "1")
		if !errors.Is(err, ErrSizeLimit) || !c.LoggedIn() || u != "" || h != nil || strings.Contains(err.Error(), "private") {
			t.Fatal("size limit was confused with expired login or leaked data")
		}
	}
}

func TestDoNotLeakCredentials(t *testing.T) {
	for _, target := range []string{"https://drive.quark.cn.evil.example/", "https://evildrive.quark.cn/", "http://dl.drive.quark.cn/", "https://user@dl.drive.quark.cn/", "https://dl.drive.quark.cn:999/", "file:///etc/passwd"} {
		c := newClient(handler(func(req *http.Request) (*http.Response, error) {
			return reply(200, fmt.Sprintf(`{"code":0,"data":[{"download_url":%q}]}`, target+"?secret"))
		}))
		c.active.loggedIn = true
		c.entries["1"] = record{grantInfo: grantInfo{grant: "example", created: time.Now()}, item: item{Token: "test"}}
		u, h, err := c.Resolve(t.Context(), "1")
		if err == nil || u != "" || h != nil || strings.Contains(err.Error(), "secret") {
			t.Error("unsafe URL accepted or leaked")
		}
	}
	c := newClient(handler(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("secret")
	}))
	_, err := c.List(t.Context(), sample, "", "")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("upstream error leaked")
	}
}

// Manual opt-in, public metadata only. The QR challenge is never shown or
// approved. No login state or share links are written to the test log.
func TestLivePublicShare(t *testing.T) {
	link := os.Getenv("QPLAY_TEST_SHARE")
	if link == "" {
		t.Skip("set QPLAY_TEST_SHARE to test the public listing")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	c := New()
	rows, err := c.List(ctx, link, "", "")
	if err != nil || len(rows) == 0 {
		t.Fatal("list", err)
	}
	t.Logf("listed %d items, first: %d bytes, %d x %d, %d s", len(rows), rows[0].Size, rows[0].Width, rows[0].Height, rows[0].Duration)
	if !rows[0].Dir {
		if _, _, err = c.Resolve(ctx, rows[0].ID); !errors.Is(err, ErrLogin) {
			t.Fatal("guest resolution", err)
		}
	}
	qr, err := c.StartLogin(ctx)
	if err != nil || !strings.HasPrefix(qr, "data:image/png;base64,") {
		t.Fatal("QR challenge", err)
	}
	status, err := c.PollLogin(ctx)
	if err != nil || status != "waiting" {
		t.Fatal("poll", status, err)
	}
	c.Logout()
}

func TestLogoutDiscardsPendingRequests(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	c := newClient(handler(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/1/clouddrive/share/sharepage/token" {
			return reply(200, `{"code":0,"data":{"stoken":"secret"}}`)
		}
		close(arrived)
		<-release
		return reply(200, `{"code":0,"data":{"list":[{"fid":"old","file_name":"video.mkv"}]}}`)
	}))
	done := make(chan error)
	go func() { _, err := c.List(t.Context(), sample, "", ""); done <- err }()
	<-arrived
	c.Logout()
	close(release)
	if err := <-done; !errors.Is(err, errChanged) || len(c.entries) != 0 {
		t.Fatal("logout was undone by an old listing")
	}
}

func TestPageBoundaries(t *testing.T) {
	c := newClient(handler(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/1/clouddrive/share/sharepage/token" {
			return reply(200, `{"code":0,"data":{"stoken":"secret"}}`)
		}
		switch req.URL.Query().Get("_page") {
		case "1":
			return reply(200, `{"code":0,"data":{"list":[{"fid":"a","file_name":"a.mkv"}]},"metadata":{"_total":2}}`)
		case "2":
			return reply(200, `{"code":0,"data":{"list":[{"fid":"a","file_name":"a.mkv"},{"fid":"b","file_name":"b.mkv"}]},"metadata":{"_total":2}}`)
		}
		return nil, errors.New("unexpected page")
	}))
	rows, err := c.List(t.Context(), sample, "", "")
	if err != nil || len(rows) != 2 || rows[0].ID == rows[1].ID {
		t.Fatal("bad pagination", err)
	}
	again, err := c.List(t.Context(), sample, "", "")
	if err != nil || len(again) != 2 || again[0].ID != rows[0].ID {
		t.Fatal("entry IDs must be stable", err)
	}
}
