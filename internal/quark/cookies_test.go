package quark

import (
	"bytes"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func cookieURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func savedLogin(t *testing.T, jar *loginJar) []byte {
	t.Helper()
	data, err := jar.snapshot()
	if err != nil || len(data) == 0 {
		t.Fatal("missing login snapshot", err)
	}
	return data
}

func TestLoginJarScope(t *testing.T) {
	j := newLoginJar()
	uop := cookieURL("https://uop.quark.cn/cas/ajax/getTokenForQrcodeLogin?token=excluded-query")
	j.SetCookies(uop, []*http.Cookie{
		{Name: "private", Value: "excluded-private", Path: "/"},
		{Name: "uop", Value: "excluded-uop", Domain: "uop.quark.cn", Path: "/"},
		{Name: "qr_session", Value: "excluded-qr", Domain: ".quark.cn", Path: "/"},
		{Name: "login", Value: "shared", Domain: ".QUARK.CN", Path: "/", Secure: true, HttpOnly: true},
	})
	if len(j.Cookies(uop)) != 4 {
		t.Fatal("pending QR session must remain available in memory")
	}
	j.SetCookies(cookieURL("https://pan.quark.cn/account/info?st=excluded-ticket"), []*http.Cookie{
		{Name: "login", Value: "local", Path: "/", Quoted: true, Raw: "excluded-raw", Unparsed: []string{"excluded-attr"}},
		{Name: "account", Value: "path", Path: "relative"},
		{Name: "child", Value: "hosttree", Domain: ".pan.quark.cn", Path: "/account"},
		{Name: "service_ticket", Value: "excluded-st", Path: "/"},
		{Name: "bad", Value: "excluded-other", Domain: ".drive-pc.quark.cn"},
		{Name: "confusable", Value: "excluded-unicode", Domain: ".quar\u212a.cn"},
	})
	j.SetCookies(cookieURL("https://drive-pc.quark.cn/1/clouddrive/member"), []*http.Cookie{
		{Name: "drive", Value: "drive-only", Path: "/1/clouddrive", Secure: true},
		{Name: "stoken", Value: "excluded-grant", Domain: ".quark.cn"},
	})
	j.SetCookies(cookieURL("https://drive-pc.quark.cn/1/clouddrive/share/sharepage/detail?stoken=excluded-share"),
		[]*http.Cookie{{Name: "grant", Value: "excluded-grant", Path: "/"}})
	j.SetCookies(cookieURL("https://drive-pc.quark.cn/1/clouddrive/file/download"),
		[]*http.Cookie{{Name: "media", Value: "excluded-media", Domain: ".quark.cn", Path: "/"}})
	j.SetCookies(cookieURL("https://other.quark.cn/"), []*http.Cookie{{Name: "other", Value: "excluded", Domain: ".quark.cn"}})
	data := savedLogin(t, j)
	if bytes.Contains(data, []byte("excluded")) || bytes.Contains(data, []byte("https://")) {
		t.Fatal("unrelated data in snapshot")
	}
	r := newLoginJar()
	if err := r.restore(data); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{
		"https://pan.quark.cn/":                         "login=shared; login=\"local\"",
		"http://pan.quark.cn/account/info":              "account=path; child=hosttree; login=\"local\"",
		"https://pan.quark.cn/accounting":               "login=shared; login=\"local\"",
		"https://sub.pan.quark.cn/account/info":         "child=hosttree; login=shared",
		"https://drive-pc.quark.cn/1/clouddrive/member": "drive=drive-only; login=shared",
		"https://media.drive.quark.cn/":                 "login=shared",
		uop.String():                                    "login=shared",
		"https://notquark.cn/":                          "",
	} {
		req := &http.Request{Header: make(http.Header)}
		for _, c := range r.Cookies(cookieURL(address)) {
			req.AddCookie(c)
		}
		if req.Header.Get("Cookie") != want {
			t.Errorf("incorrect cookie scope for %s", cookieURL(address).Host)
		}
	}
	if !bytes.Equal(data, savedLogin(t, r)) {
		t.Fatal("restoring modified the saved attributes")
	}
}

func TestLoginJarRotationAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j := newLoginJar()
		base := cookieURL("https://pan.quark.cn/")
		drive := cookieURL("https://drive-pc.quark.cn/1/clouddrive/share/sharepage/detail")
		past := time.Now().Add(-time.Minute)
		j.SetCookies(base, []*http.Cookie{
			{Name: "login", Value: "old", Domain: ".quark.cn"},
			{Name: "pan", Value: "session"},
			{Name: "until", Value: "expires", Expires: time.Now().Add(90 * time.Second)},
		})
		j.SetCookies(drive, []*http.Cookie{{Name: "login", Value: "new", Domain: "quark.cn", Path: "/", MaxAge: 60, Expires: past}})
		time.Sleep(40 * time.Second)
		data := savedLogin(t, j)
		if bytes.Contains(data, []byte("old")) {
			t.Fatal("superseded cookie retained")
		}
		r := newLoginJar()
		if err := r.restore(data); err != nil {
			t.Fatal(err)
		}
		if got := r.Cookies(drive); len(got) != 1 || got[0].Value != "new" {
			t.Fatal("rotation from drive was not restored")
		}
		time.Sleep(20 * time.Second)
		if len(r.Cookies(drive)) != 0 || len(r.Cookies(base)) != 2 {
			t.Fatal("Max-Age restarted on restore")
		}
		time.Sleep(30 * time.Second)
		if got := r.Cookies(base); len(got) != 1 || got[0].Name != "pan" {
			t.Fatal("session and absolute expiry handling differ")
		}
		r.SetCookies(base, []*http.Cookie{{Name: "pan", MaxAge: -1, Domain: ".pan.quark.cn"}})
		if data, err := r.snapshot(); err != nil || data != nil {
			t.Fatal("deleted or expired cookies remain")
		}
		j.SetCookies(base, []*http.Cookie{{Name: "pan", Expires: past}})
		if data, err := j.snapshot(); err != nil || data != nil {
			t.Fatal("expired update did not delete cookie")
		}
	})
}

func TestLoginJarRejectInvalidRestore(t *testing.T) {
	base := cookieURL("https://pan.quark.cn/")
	j := newLoginJar()
	j.SetCookies(base, []*http.Cookie{{Name: "login", Value: "fixture"}})
	data := savedLogin(t, j)
	if err := j.restore(data); err == nil {
		t.Fatal("overwrote existing state")
	}
	for _, b := range [][]byte{nil, []byte("not json"), []byte("[]"),
		bytes.ReplaceAll(data, []byte("pan.quark.cn"), []byte("untrusted.invalid")),
		[]byte(`[{"Name":"login","Domain":"pan.quark.cn","Path":"/"},{"Name":"bad","Domain":"cn","Path":"/"}]`),
	} {
		fresh := newLoginJar()
		if err := fresh.restore(b); err == nil || len(fresh.Cookies(base)) != 0 {
			t.Fatal("accepted or partially applied an invalid snapshot")
		}
	}
}

func TestLoginJarConcurrent(t *testing.T) {
	j := newLoginJar()
	base := cookieURL("https://drive-pc.quark.cn/")
	var wg sync.WaitGroup
	for _, name := range strings.Fields("one two three four") {
		wg.Go(func() {
			for range 20 {
				j.SetCookies(base, []*http.Cookie{{Name: name, Value: "fixture"}})
				j.Cookies(base)
				if _, err := j.snapshot(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	r := newLoginJar()
	if r.restore(savedLogin(t, j)) != nil || len(r.Cookies(base)) != 4 || !reflect.DeepEqual(j.Cookies(base), r.Cookies(base)) {
		t.Fatal("concurrent writes lost data or changed ordering")
	}
}
