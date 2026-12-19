package quark

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"time"
)

// The vault exclusively holds the cookie snapshot for a confirmed account.
type sessionVault interface {
	Load() ([]byte, error)
	Save([]byte) error
	Clear() error
}

type sessionCheck struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

var (
	errRetryLogin = errors.New("暂时无法验证夸克登录，已保留本机登录信息，请稍后重试")
	errClearLogin = errors.New("无法清除本机保存的登录信息，请检查目录权限后重试")
)

func NewPersistent(dir string) *Client {
	return newPersistentClient(http.DefaultTransport, newSessionVault(dir))
}

func newPersistentClient(rt http.RoundTripper, v sessionVault) *Client {
	c := newClient(rt)
	c.vault = v
	c.mu.Lock()
	c.restoreLocked()
	c.mu.Unlock()
	return c
}

// A candidate stays separate from the guest jar until the server confirms it.
// Local playback and offline downloads remain available during this check.
func (c *Client) restoreLocked() {
	c.verification = nil
	if c.vault == nil {
		return
	}
	data, e := c.vault.Load()
	defer clear(data)
	if e != nil {
		c.loginNotice = "无法读取已保存的登录信息，请重新扫码登录"
		return
	}
	if len(data) == 0 {
		return
	}
	candidate := newSession(c.transport)
	if candidate.jar.restore(data) != nil {
		c.expireLocked()
		return
	}
	c.lastSaved = sha256.Sum256(data)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	check := &sessionCheck{done: make(chan struct{}), cancel: cancel}
	c.verification = check
	go c.verify(ctx, check, candidate)
}

func (c *Client) verify(ctx context.Context, check *sessionCheck, candidate *session) {
	defer check.cancel()
	res, err := candidate.request(ctx, drive+"member", pc(), nil)
	if err == nil {
		err = res.check()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(check.done)
	// Ignore results after sign-out or a switch to a different account.
	if c.verification != check {
		return
	}
	switch {
	case err == nil:
		c.acceptLocked(candidate)
	case errors.Is(err, ErrLogin):
		c.expireLocked()
	default:
		// Never replace a saved session with cookies from a network error page.
		check.err = errRetryLogin
	}
}

// Restore joins the startup request, or retries after a temporary failure.
func (c *Client) Restore(ctx context.Context) (bool, error) {
	c.mu.Lock()
	if c.verification != nil && c.verification.err != nil {
		c.restoreLocked()
	}
	check := c.verification
	c.mu.Unlock()
	if check != nil {
		select {
		case <-ctx.Done():
			return false, errRetryLogin
		case <-check.done:
			if check.err != nil {
				return false, check.err
			}
		}
	}
	return c.LoggedIn(), nil
}

func (c *Client) LoginStatus() (bool, string, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state := ""
	if c.verification != nil {
		state = "checking"
		if c.verification.err != nil {
			state = "retry"
		}
	}
	return c.active.loggedIn, state, c.loginNotice
}

func (c *Client) acceptLocked(s *session) {
	c.pending = nil
	if c.verification != nil {
		c.verification.cancel()
		c.verification = nil
	}
	s.loggedIn = true
	c.active = s
	c.loginNotice = ""
	// Prior listings used a different session. Refresh grants on first use.
	for id, r := range c.entries {
		r.grant = ""
		r.item.Token = ""
		c.entries[id] = r
	}
	c.saveLocked(s)
}

func (c *Client) saveLocked(s *session) {
	if c.vault == nil {
		return
	}
	data, err := s.jar.snapshot()
	defer clear(data)
	if err == nil && len(data) > 0 {
		digest := sha256.Sum256(data)
		if digest == c.lastSaved {
			return
		}
		if c.vault.Save(data) == nil {
			c.lastSaved = digest
			c.loginNotice = ""
			return
		}
	}
	// Don't restore a previous account if persisting its replacement failed.
	c.lastSaved = [32]byte{}
	c.loginNotice = "登录成功，但本机无法保存登录状态，下次启动需重新扫码"
	if c.vault.Clear() != nil {
		c.loginNotice = errClearLogin.Error()
	}
}

func (c *Client) afterRequest(s *session, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == s {
		c.updateLocked(s, err)
	}
}

func (c *Client) updateLocked(s *session, err error) {
	if !s.loggedIn {
		return
	}
	if errors.Is(err, ErrLogin) {
		c.expireLocked()
	} else if err == nil {
		c.saveLocked(s) // persist rotated cookies
	}
}

func (c *Client) expireLocked() {
	c.active = newSession(c.transport)
	c.verification = nil
	c.lastSaved = [32]byte{}
	c.loginNotice = "夸克登录已失效，请重新扫码"
	if c.vault != nil && c.vault.Clear() != nil {
		c.loginNotice = errClearLogin.Error()
	}
}

func (c *Client) resetLocked() {
	c.active = newSession(c.transport)
	c.pending = nil
	if c.verification != nil {
		c.verification.cancel()
		c.verification = nil
	}
	c.lastSaved = [32]byte{}
	c.loginNotice = ""
	clear(c.entries)
}

// Close detaches pending operations before releasing single-instance ownership.
// Unlike an explicit Logout, normal application shutdown keeps the vault.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked()
}

func (c *Client) Logout() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vault != nil && c.vault.Clear() != nil {
		return errClearLogin
	}
	c.resetLocked()
	return nil
}
