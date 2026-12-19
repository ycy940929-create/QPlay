//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"local/qplay/internal/player"
	"local/qplay/internal/quark"
)

type localSource []byte

func (clip localSource) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://media.drive.quark.cn/hidden-url" || r.Header.Get("Cookie") != "fake-cookie" || r.Header.Get("Range") == "" {
		return nil, fmt.Errorf("invalid fixture request")
	}
	w := httptest.NewRecorder()
	http.ServeContent(w, r, "demo.mkv", time.Time{}, bytes.NewReader(clip))
	return w.Result(), nil
}

// Exercise the same HTTP API used by WebView2. Only the account and the CDN
// are simulated. The actual mpv process decodes, pauses, seeks and resumes.
func TestHeadlessApp(t *testing.T) {
	if os.Getenv("QPLAY_E2E") != "1" {
		t.Skip("set QPLAY_E2E=1 to use FFmpeg and mpv")
	}
	dir := t.TempDir()
	mkv := filepath.Join(dir, "demo.mkv")
	ff := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24:duration=18", "-f", "lavfi", "-i", "sine=frequency=440:duration=18", "-map", "0:v", "-map", "1:a", "-map", "1:a", "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "pools=2:frame-threads=2:log-level=error", "-g", "24", "-c:a", "aac", mkv)
	if out, err := ff.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	clip, err := os.ReadFile(mkv)
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = localSource(clip)
	defer func() { http.DefaultTransport = old }()
	wrapper := filepath.Join(dir, "headless")
	skin, err := os.ReadFile("packaging/qplay.lua")
	if err != nil || os.WriteFile(filepath.Join(dir, "qplay.lua"), skin, 0600) != nil {
		t.Fatal("could not prepare playback overlay")
	}
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec mpv --no-terminal --vo=null --ao=null --hwdec=no \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f := &fakeCloud{file: quark.Entry{ID: "id1", Name: "原画演示.mkv", Duration: 18, Width: 320, Height: 180, Size: int64(len(clip))}}
	start := func() (*app, *httptest.Server) {
		ts := httptest.NewUnstartedServer(nil)
		a := newApp(ts.Listener.Addr().String(), wrapper, dir, f)
		ts.Config.Handler = a
		ts.Start()
		return a, ts
	}
	a, ts := start()
	defer func() { a.close(); ts.Close() }()
	client := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext}, Timeout: 12 * time.Second}
	defer client.CloseIdleConnections()
	call := func(op, body string) string {
		t.Helper()
		r, _ := http.NewRequestWithContext(context.Background(), "POST", ts.URL+"/api/"+op, strings.NewReader(body))
		r.Header.Set("X-QPlay", a.secret)
		r.Header.Set("Origin", ts.URL)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var msg json.RawMessage
		if json.NewDecoder(res.Body).Decode(&msg) != nil || res.StatusCode != 200 || bytes.Contains(msg, []byte("hidden-url")) || bytes.Contains(msg, []byte("fake-cookie")) {
			t.Fatalf("unexpected %s reply %d: %s", op, res.StatusCode, msg)
		}
		return string(msg)
	}
	wait := func(check func(player.Status) bool) {
		t.Helper()
		var latest string
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
			latest = call("status", "{}")
			var out struct{ Now struct{ State player.Status } }
			if json.Unmarshal([]byte(latest), &out) == nil && check(out.Now.State) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("unexpected playback state %s", latest)
	}
	call("list", "{}")
	call("login", "{}")
	call("poll", "{}")
	call("play", `{"id":"id1"}`)
	wait(func(s player.Status) bool { return s.Loaded && s.Position > 0.1 && s.Width == 320 && s.Height == 180 })
	call("control", `{"action":"pause"}`)
	wait(func(s player.Status) bool { return s.Paused })
	call("control", `{"action":"speed","position":1.25}`)
	call("control", `{"action":"volume","position":37}`)
	call("control", `{"action":"mute"}`)
	wait(func(s player.Status) bool { return s.Mute && s.Volume == 37 && s.Speed == 1.25 })
	call("control", `{"action":"mute"}`)
	call("control", `{"action":"speed","position":1}`)
	wait(func(s player.Status) bool { return !s.Mute && s.Speed == 1 })
	// The rolling rate is sampled once a second, including while paused.
	var report struct {
		Now struct{ Rate, Required int64 }
	}
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		if json.Unmarshal([]byte(call("status", "{}")), &report) == nil && report.Now.Rate > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if report.Now.Required != int64(len(clip))/18 || report.Now.Rate <= 0 {
		t.Fatal("missing stream rate")
	}
	call("control", `{"action":"audio"}`)
	call("control", `{"action":"subtitle"}`)
	call("control", `{"action":"seek","position":8}`)
	wait(func(s player.Status) bool { return s.Position >= 8 && s.Position < 9 })
	call("stop", "{}")
	a.close()
	ts.Close()
	a, ts = start()
	if got := call("list", "{}"); !strings.Contains(got, `"start":8`) {
		t.Fatalf("missing bookmark %s", got)
	}
	call("login", "{}")
	call("poll", "{}")
	call("play", `{"id":"id1"}`)
	wait(func(s player.Status) bool { return s.Loaded && s.Position >= 8 && s.Position < 10 })
	call("logout", "{}")
	if a.active != nil || f.logged {
		t.Fatal("logout did not end playback")
	}
	a.choose = func() (string, error) { return "", nil }
	if got := call("local", `{"link":"https://invalid/ignore.mkv"}`); !strings.Contains(got, `"cancelled":true`) {
		t.Fatal("cancelling file selection launched playback")
	}
	a.choose = func() (string, error) { return mkv, nil }
	call("local", "{}")
	wait(func(s player.Status) bool { return s.Loaded && s.Width == 320 && s.Height == 180 && s.Position > 0 })
	if got := call("status", "{}"); strings.Contains(got, dir) || !strings.Contains(got, `"local":true`) || f.logged {
		t.Fatal("local playback exposed path or required login")
	}
	call("control", `{"action":"pause"}`)
	wait(func(s player.Status) bool { return s.Paused })
	call("control", `{"action":"seek","position":7}`)
	wait(func(s player.Status) bool { return s.Position >= 7 && s.Position < 8 })
	call("stop", "{}")
	call("local", "{}")
	wait(func(s player.Status) bool { return s.Loaded && s.Position >= 7 && s.Position < 9 })
	call("stop", "{}")
	// The embedded disk reader feeds real mpv from an authorized fake
	// source. Closing the player must not remove or re-encode the video.
	a.folder = filepath.Join(dir, "saved")
	call("poll", "{}")
	call("list", "{}")
	call("download", `{"id":"id1","restart":true}`)
	wait(func(s player.Status) bool { return s.Loaded && s.Position > 0 && s.Width == 320 && s.Height == 180 })
	call("stop", "{}")
	for deadline := time.Now().Add(3 * time.Second); a.downloading() && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	task := a.getTask("id1")
	if task == nil {
		t.Fatal("task disappeared")
	}
	path, err := task.LocalPath()
	if err != nil {
		t.Fatal(err, task.Info())
	}
	if content, err := os.ReadFile(path); err != nil || !bytes.Equal(content, clip) {
		t.Fatal("original changed")
	}
	a.close()
	ts.Close()
	a, ts = start()
	call("download", `{"id":"id1"}`)
	wait(func(s player.Status) bool { return s.Loaded && s.Position > 0 && s.Width == 320 && s.Height == 180 })
	if f.logged {
		t.Fatal("completed download needed cloud session")
	}
	call("stop", "{}")
	call("task", `{"id":"id1","action":"forget"}`)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("forget removed original")
	}
}
