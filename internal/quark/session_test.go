package quark

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// No authentication data from outside the test enters this fake transport.
func simulateLogin(t *testing.T, v sessionVault) *Client {
	t.Helper()
	c := newPersistentClient(handler(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/cas/ajax/getTokenForQrcodeLogin":
			return reply(200, `{"status":2000000,"data":{"members":{"token":"mock-qr-only"}}}`, "qr_private=mock-pending; Path=/; Secure")
		case "/cas/ajax/getServiceTicketByQrcodeToken":
			return reply(200, `{"status":2000000,"data":{"members":{"service_ticket":"mock-once"}}}`)
		case "/account/info":
			return reply(302, "", "q_session=mock-account-1; Domain=.quark.cn; Path=/; Secure; HttpOnly")
		case "/1/clouddrive/member":
			if k, e := r.Cookie("q_session"); e == nil && k.Value == "mock-account-1" {
				return reply(200, `{"code":0}`)
			}
		}
		return reply(401, `{"code":31001}`)
	}), v)
	if _, err := c.StartLogin(t.Context()); err != nil {
		t.Fatal(err)
	}
	if data, err := v.Load(); err != nil || len(data) > 0 {
		t.Fatal("unconfirmed login was stored")
	}
	if state, err := c.PollLogin(t.Context()); err != nil || state != "success" || !c.LoggedIn() {
		t.Fatalf("confirm failed: %s %v", state, err)
	}
	return c
}

type fakeVault struct {
	data                []byte
	failSave, failClear bool
}

func (v *fakeVault) Load() ([]byte, error) { return bytes.Clone(v.data), nil }
func (v *fakeVault) Save(b []byte) error {
	if v.failSave {
		return errors.New("private vault failure")
	}
	v.data = bytes.Clone(b)
	return nil
}
func (v *fakeVault) Clear() error {
	if v.failClear {
		return errors.New("private clear failure")
	}
	v.data = nil
	return nil
}
func waitCheck(t *testing.T, c *Client) {
	t.Helper()
	c.mu.RLock()
	ck := c.verification
	c.mu.RUnlock()
	if ck != nil {
		select {
		case <-ck.done:
		case <-time.After(4 * time.Second):
			t.Fatal("session check timeout")
		}
	}
}
func assertRestored(t *testing.T, v sessionVault, want, next string) *Client {
	t.Helper()
	var hits atomic.Int32
	c := newPersistentClient(handler(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		k, e := r.Cookie("q_session")
		if r.URL.Path != "/1/clouddrive/member" || e != nil || k.Value != want {
			return reply(401, `{"code":31001}`)
		}
		return reply(200, `{"code":0}`, "q_session="+next+"; Domain=.quark.cn; Path=/; Secure; HttpOnly")
	}), v)
	waitCheck(t, c)
	if logged, state, notice := c.LoginStatus(); !logged || state != "" || notice != "" || hits.Load() != 1 {
		t.Fatalf("auto login failed: logged=%v state=%s notice=%q", logged, state, notice)
	}
	return c
}
func TestSessionRestartAndRotation(t *testing.T) {
	v := &fakeVault{}
	c := simulateLogin(t, v)
	c.Close()
	if len(v.data) == 0 || bytes.Contains(v.data, []byte("mock-once")) || bytes.Contains(v.data, []byte("mock-pending")) || bytes.Contains(v.data, []byte("mock-qr-only")) {
		t.Fatal("bad login snapshot")
	}
	assertRestored(t, v, "mock-account-1", "mock-account-2").Close()
	c = assertRestored(t, v, "mock-account-2", "mock-account-3")
	if c.Logout() != nil || c.LoggedIn() || len(v.data) > 0 {
		t.Fatal("logout did not clear saved state")
	}
}
func TestSessionNetworkFailureAndExpiry(t *testing.T) {
	v := &fakeVault{}
	simulateLogin(t, v).Close()
	initial := bytes.Clone(v.data)
	var n atomic.Int32
	c := newPersistentClient(handler(func(r *http.Request) (*http.Response, error) {
		switch n.Add(1) {
		case 1:
			return reply(503, "offline", "q_session=; Domain=.quark.cn; Path=/; Max-Age=0")
		case 2:
			if _, err := r.Cookie("q_session"); err == nil {
				return reply(200, `{"code":0}`)
			}
		}
		return reply(401, `{"code":31001}`)
	}), v)
	waitCheck(t, c)
	if logged, state, _ := c.LoginStatus(); logged || state != "retry" || !bytes.Equal(initial, v.data) {
		t.Fatal("transient failure lost login")
	}
	if ok, err := c.Restore(t.Context()); !ok || err != nil {
		t.Fatal("retry failed", err)
	}
	if _, err := c.List(t.Context(), sample, "", ""); !errors.Is(err, ErrLogin) || c.LoggedIn() || len(v.data) != 0 {
		t.Fatal("live expiry not forgotten")
	}
	simulateLogin(t, v).Close()
	c = newPersistentClient(handler(func(*http.Request) (*http.Response, error) { return reply(401, "expired") }), v)
	waitCheck(t, c)
	if ok, err := c.Restore(t.Context()); ok || err != nil || len(v.data) != 0 {
		t.Fatal("startup expiry not forgotten")
	}
}
func TestSessionLogoutDuringCheck(t *testing.T) {
	v := &fakeVault{}
	simulateLogin(t, v).Close()
	started := make(chan struct{})
	c := newPersistentClient(handler(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return reply(200, `{"code":0}`)
	}), v)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("did not start")
	}
	if logged, state, _ := c.LoginStatus(); logged || state != "checking" {
		t.Fatal("unconfirmed login exposed")
	}
	c.mu.RLock()
	done := c.verification.done
	c.mu.RUnlock()
	if c.Logout() != nil {
		t.Fatal("logout failed")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("did not cancel")
	}
	if c.LoggedIn() || len(v.data) > 0 {
		t.Fatal("outdated response resurrected session")
	}
}
func TestSessionStorageFailures(t *testing.T) {
	v := &fakeVault{failSave: true}
	c := simulateLogin(t, v)
	if logged, _, msg := c.LoginStatus(); !logged || msg == "" || strings.Contains(msg, "private") {
		t.Fatal("no safe save error")
	}
	v.failClear = true
	if !errors.Is(c.Logout(), errClearLogin) {
		t.Fatal("logout silently succeeded")
	}
	v.failClear = false
	if c.Logout() != nil {
		t.Fatal("retry failed")
	}
	v.data = []byte("bad data")
	c = newPersistentClient(handler(func(*http.Request) (*http.Response, error) { panic("bad data must not be sent") }), v)
	if ok, e := c.Restore(context.Background()); ok || e != nil || len(v.data) != 0 {
		t.Fatal("invalid snapshot accepted")
	}
}
