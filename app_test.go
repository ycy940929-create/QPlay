package main

import (
	"context"
	"fmt"
	"local/qplay/internal/quark"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeCloud struct {
	logged bool
	file   quark.Entry
}

func (f *fakeCloud) List(context.Context, string, string, string) ([]quark.Entry, error) {
	return []quark.Entry{f.file}, nil
}
func (f *fakeCloud) Resolve(context.Context, string) (string, http.Header, error) {
	return "https://media.drive.quark.cn/hidden-url", http.Header{"Cookie": {"fake-cookie"}}, nil
}
func (f *fakeCloud) LoggedIn() bool                             { return f.logged }
func (f *fakeCloud) StartLogin(context.Context) (string, error) { return "test", nil }
func (f *fakeCloud) PollLogin(context.Context) (string, error) {
	f.logged = true
	return "success", nil
}
func (f *fakeCloud) LoginStatus() (bool, string, string)   { return f.logged, "", "" }
func (f *fakeCloud) Restore(context.Context) (bool, error) { return f.logged, nil }
func (f *fakeCloud) Logout() error                         { f.logged = false; return nil }
func (f *fakeCloud) Close()                                { f.logged = false }

func TestLocalAPI(t *testing.T) {
	const h = "127.0.0.1:11111"
	f := &fakeCloud{file: quark.Entry{Name: "中文.mkv", ID: "fixture", Size: 400}}
	a := newApp(h, "", t.TempDir(), f)
	defer a.close()
	call := func(host, origin, key, op, body string, code int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "http://"+host+"/api/"+op, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-QPlay", key)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s got HTTP %d, want %d", op, w.Code, code)
		}
		if strings.Contains(w.Body.String(), "fake-cookie") || strings.Contains(w.Body.String(), "hidden-url") {
			t.Fatal("leaked media info")
		}
		return w.Body.String()
	}
	for _, x := range [][3]string{{h, "", ""}, {"attacker.example", "", a.secret}, {h, "http://attacker.example", a.secret}} {
		call(x[0], x[1], x[2], "login", "{}", 404)
	}
	good := func(op, body string, code int) string { return call(h, "http://"+h, a.secret, op, body, code) }
	good("list", strings.Repeat("a", 20000), 400)
	got := good("list", "{}", 200)
	if !strings.Contains(got, "中文.mkv") || !strings.Contains(got, `"playable":true`) {
		t.Error("list", got)
	}
	if !strings.Contains(good("play", `{"id":"fixture"}`, 400), `"code":"login"`) {
		t.Fatal("no login guidance")
	}
	good("poll", "{}", 200)
	good("play", `{"id":"https://example.com/anything"}`, 400)
	// Late key repeats from a closed player are harmless.
	good("control", `{"id":"fixture","action":"volume-up"}`, 200)
	good("control", `{"action":"volume-up"}`, 400)
	if got := good("restore", "{}", 200); !strings.Contains(got, `"logged":true`) {
		t.Fatal("restore status missing")
	}
	good("logout", "{}", 200)
	if got := good("restore", "{}", 200); !strings.Contains(got, `"logged":false`) {
		t.Fatal("restored after logout")
	}
	if f.logged || len(a.files) != 0 {
		t.Fatal("logout did not reset app")
	}
	for _, n := range []string{"a.m3u", "a.m3u8", "a.exe", "a.cmd", "x.bat", "nonmedia", "note.txt"} {
		if playable(quark.Entry{Name: n, Size: 42}) {
			t.Fatal(n)
		}
	}
}
func TestProgress(t *testing.T) {
	dir := t.TempDir()
	f := &fakeCloud{file: quark.Entry{Name: "Do not store me.mkv", ID: "fixture", Size: 200}}
	a := newApp("local", "", dir, f)
	for i := range 520 {
		a.bookmarks[fmt.Sprint(i)] = bookmark{10, int64(i)}
	}
	a.bookmarks["fixture"] = bookmark{6, 999}
	if err := a.saveLocked(); err != nil {
		t.Fatal(err)
	}
	a.close()
	b := newApp("local", "", dir, f)
	if len(b.bookmarks) != 500 || b.bookmarks["fixture"].Seconds != 6 {
		t.Fatal("bad saved progress")
	}
	if _, e := b.api(t.Context(), "list", params{Link: "fake-link"}); e != nil || b.files["fixture"].Start != 6 {
		t.Fatal("start lost")
	}
	if _, e := b.api(t.Context(), "clear", params{}); e != nil {
		t.Fatal(e)
	}
	data, err := os.ReadFile(filepath.Join(dir, "progress.json"))
	if err != nil || string(data) != "{}" {
		t.Fatal("clear did not persist")
	}
}
