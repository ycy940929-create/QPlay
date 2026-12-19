package quark

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The standard jar owns request matching. Keep the attributes it omits from
// Cookies separately, in creation order (important for matching names).
type loginJar struct {
	mu    sync.Mutex
	live  *cookiejar.Jar
	saved []loginCookie
	used  bool
}

type cookieKey struct{ Domain, Path, Name string }

type loginCookie struct {
	cookieKey
	Value                              string
	HostOnly, Secure, HttpOnly, Quoted bool
	Partitioned                        bool          `json:",omitempty"`
	SameSite                           http.SameSite `json:",omitempty"`
	Expires                            time.Time     `json:",omitzero"`
}

func newLoginJar() *loginJar {
	live, _ := cookiejar.New(nil)
	return &loginJar{live: live}
}

func (j *loginJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.live.Cookies(u)
}

func (c loginCookie) native() *http.Cookie {
	v := &http.Cookie{Name: c.Name, Value: c.Value, Path: c.Path, Expires: c.Expires,
		Secure: c.Secure, HttpOnly: c.HttpOnly, Quoted: c.Quoted, SameSite: c.SameSite, Partitioned: c.Partitioned}
	if !c.HostOnly {
		v.Domain = c.Domain
	}
	return v
}

func (c loginCookie) valid() bool {
	switch c.Domain {
	case "pan.quark.cn", "drive-pc.quark.cn":
	case "quark.cn":
		if c.HostOnly {
			return false
		}
	default:
		return false
	}
	name := strings.ToLower(strings.TrimLeft(c.Name, "_"))
	switch name {
	case "stoken", "pwd_id", "passcode", "fid_token", "fids_token", "service_ticket", "ticket", "st":
		return false
	}
	return !strings.HasPrefix(name, "qr") && !strings.HasPrefix(name, "share_") &&
		strings.HasPrefix(c.Path, "/") && !strings.ContainsAny(c.Path, "?#") && c.native().Valid() == nil
}

func (c loginCookie) expired(now time.Time) bool {
	return !c.Expires.IsZero() && !c.Expires.After(now)
}

// The standard jar rejects non-ASCII Domain attributes. Unicode case folding
// alone could turn an invalid domain into an allowed one on the next launch.
func cookieDomain(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return r > 127 }) >= 0 {
		return ""
	}
	return strings.ToLower(s)
}

func (j *loginJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	j.live.SetCookies(u, cookies)
	j.used = true

	host := strings.TrimSuffix(cookieDomain(u.Hostname()), ".")
	if u.Scheme != "https" || (host != "pan.quark.cn" && host != "drive-pc.quark.cn" && host != "uop.quark.cn") {
		return
	}
	// RFC 6265 default path is the literal directory, with no path cleaning.
	dir := "/"
	if n := strings.LastIndexByte(u.Path, '/'); n > 0 && strings.HasPrefix(u.Path, "/") {
		dir = u.Path[:n]
	}
	for _, raw := range cookies {
		domain := host
		if raw.Domain != "" {
			domain = cookieDomain(strings.TrimPrefix(raw.Domain, "."))
			if domain != host && domain != "quark.cn" {
				continue
			}
		}
		path := raw.Path
		if !strings.HasPrefix(path, "/") {
			path = dir
		}
		key := cookieKey{domain, path, raw.Name}
		i := slices.IndexFunc(j.saved, func(c loginCookie) bool { return c.cookieKey == key })
		// Share and media responses may rotate a login cookie, but must
		// never introduce new download or share grants into the snapshot.
		if i < 0 && (strings.Contains(u.Path, "/share/") || strings.HasSuffix(u.Path, "/file/download")) {
			continue
		}
		c := loginCookie{cookieKey: key, Value: raw.Value, HostOnly: raw.Domain == "",
			Secure: raw.Secure, HttpOnly: raw.HttpOnly, Quoted: raw.Quoted, SameSite: raw.SameSite,
			Partitioned: raw.Partitioned, Expires: raw.Expires.UTC()}
		if raw.MaxAge > 0 {
			c.Expires = now.Add(time.Duration(raw.MaxAge) * time.Second).UTC()
		}
		switch {
		case raw.MaxAge < 0 || c.expired(now) || !c.valid():
			if i >= 0 {
				j.saved = slices.Delete(j.saved, i, i+1)
			}
		case i >= 0:
			j.saved[i] = c
		default:
			j.saved = append(j.saved, c)
		}
	}
}

func (j *loginJar) snapshot() ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	j.saved = slices.DeleteFunc(j.saved, func(c loginCookie) bool { return c.expired(now) })
	if len(j.saved) == 0 {
		return nil, nil
	}
	return json.Marshal(j.saved)
}

func (j *loginJar) restore(data []byte) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	invalid := errors.New("本机登录信息已失效，请重新扫码")
	var saved []loginCookie
	if j.used || json.Unmarshal(data, &saved) != nil {
		return invalid
	}
	now := time.Now()
	saved = slices.DeleteFunc(saved, func(c loginCookie) bool { return c.expired(now) })
	if len(saved) == 0 {
		return invalid
	}
	seen := make(map[cookieKey]bool, len(saved))
	for _, c := range saved {
		if !c.valid() || seen[c.cookieKey] {
			return invalid
		}
		seen[c.cookieKey] = true
	}
	for _, c := range saved {
		u := &url.URL{Scheme: "https", Host: c.Domain, Path: c.Path}
		j.live.SetCookies(u, []*http.Cookie{c.native()})
	}
	j.saved, j.used = saved, true
	return nil
}
