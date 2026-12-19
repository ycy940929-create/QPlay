package player

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"local/qplay/internal/stream"
)

// Replace only the upstream transport. The real mpv binary must use the same
// HTTP handler, IPC, and seek/resume path as a normal Quark playback session.
type fixtureCDN struct {
	path string
	hits atomic.Int32
}

func (cdn *fixtureCDN) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "media.drive.quark.cn" || !strings.HasPrefix(r.Header.Get("Range"), "bytes=") || r.Header.Get("Cookie") != "session=test" {
		return nil, fmt.Errorf("missing range or simulated authorization")
	}
	cdn.hits.Add(1)
	file, err := os.Open(cdn.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	w := httptest.NewRecorder()
	http.ServeContent(w, r, "fixture.mkv", time.Time{}, file)
	return w.Result(), nil
}

// QPLAY_E2E=1 go test -count=1 -run TestMPVPlayback ./internal/player
// Requires mpv and FFmpeg with libx265 on PATH. No accounts or internet needed.
func TestMPVPlayback(t *testing.T) {
	if os.Getenv("QPLAY_E2E") != "1" {
		t.Skip("enable the optional media integration test with QPLAY_E2E=1")
	}
	mpv, err := exec.LookPath("mpv")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "fixture.mkv")
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=480x270:rate=24:duration=12",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=12",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "pools=2:frame-threads=2:log-level=error",
		"-b:v", "3600k", "-g", "24", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "128k", file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create HEVC/AAC MKV: %v %s", err, out)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	cdn := &fixtureCDN{path: file}
	src := stream.NewWithTransport(info.Size(), func(context.Context) (string, http.Header, error) {
		return "https://media.drive.quark.cn/source", http.Header{"Cookie": {"session=test"}}, nil
	}, cdn)
	ts := httptest.NewServer(src)
	t.Cleanup(ts.Close)
	t.Cleanup(src.Close)
	skin, err := filepath.Abs("../../packaging/qplay.lua")
	if err != nil {
		t.Fatal(err)
	}
	open := func(at int64) *Player {
		t.Helper()
		p, err := startWithOptions(mpv, ts.URL+"/fixture.mkv", "测试原片.mkv", at, []string{
			"--vo=null", "--ao=null", "--force-window=no", "--hwdec=no", "--osc=no", "--script=" + skin,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			select {
			case <-p.Done():
			default:
				_ = p.cmd.Process.Kill()
				<-p.Done()
			}
		})
		return p
	}
	wait := func(p *Player, label string, ok func(Status) bool) Status {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			s := p.Status()
			if s.Failed || s.Ended {
				break
			}
			if ok(s) {
				t.Logf("%s: %+v", label, s)
				return s
			}
			select {
			case <-p.Done():
				t.Fatalf("mpv exited during %s, player=%+v stream=%+v", label, p.Status(), src.Stats())
			case <-time.After(25 * time.Millisecond):
			}
		}
		t.Fatalf("unable to verify %s, player=%+v stream=%+v", label, p.Status(), src.Stats())
		return Status{}
	}
	stop := func(p *Player) {
		t.Helper()
		finished := make(chan struct{})
		go func() { defer close(finished); p.Stop() }()
		select {
		case <-finished:
			select {
			case <-p.Done():
			default:
				t.Fatal("Stop returned before mpv exited")
			}
			if p.Status().Failed {
				t.Fatal("mpv reported failure on clean shutdown")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("mpv did not stop")
		}
	}
	p := open(0)
	wait(p, "play", func(s Status) bool {
		return s.Loaded && s.Position > 0.15 && s.Duration >= 11.9 && s.Width == 480 && s.Height == 270 && strings.Contains(strings.ToLower(s.Codec), "hevc")
	})
	if err := p.Control("pause", 0); err != nil {
		t.Fatal(err)
	}
	wait(p, "pause", func(s Status) bool { return s.Paused })
	if err := p.Control("seek", 1); err != nil {
		t.Fatal(err)
	}
	wait(p, "start at one second", func(s Status) bool { return s.Paused && s.Position >= .9 && s.Position < 1.2 })
	for _, step := range []struct {
		action string
		want   float64
	}{{"seek-forward", 11}, {"seek-back", 1}} {
		if err := p.Control(step.action, 0); err != nil {
			t.Fatal(err)
		}
		wait(p, step.action, func(s Status) bool { return s.Paused && s.Position >= step.want-.1 && s.Position < step.want+.2 })
	}
	if err := p.Control("seek", 7); err != nil {
		t.Fatal(err)
	}
	seek := wait(p, "seek", func(s Status) bool { return s.Paused && s.Position >= 6.9 && s.Position < 7.2 })
	checkVolumeKeys(t, p, func(label string, ok func(Status) bool) { wait(p, label, ok) })
	if err := p.Control("pause", 0); err != nil {
		t.Fatal(err)
	}
	resumed := wait(p, "continue", func(s Status) bool { return !s.Paused && s.Position > seek.Position+0.25 })
	stop(p)
	saved := int64(resumed.Position)
	p = open(saved)
	wait(p, "resume in new process", func(s Status) bool {
		return s.Loaded && s.Position >= float64(saved)+0.1 && s.Position < float64(saved)+2
	})
	stop(p)
	stats := src.Stats()
	if cdn.hits.Load() < 2 || stats.Bytes <= 0 || stats.LastError != "" {
		t.Fatalf("stream failed: %+v", stats)
	}
	t.Logf("HEVC/AAC fixture %d bytes, upstream requests=%d, stats=%+v", info.Size(), cdn.hits.Load(), stats)
}

func checkVolumeKeys(t *testing.T, p *Player, wait func(string, func(Status) bool)) {
	t.Helper()
	pausedAt := p.Status().Position
	// Exercise mpv's input path, including autorepeat. The default arrow
	// bindings would seek away from the paused frame.
	send := func(args ...any) {
		t.Helper()
		if err := p.send(args...); err != nil {
			t.Fatal(err)
		}
	}
	checkVolume := func(key string, want float64) {
		t.Helper()
		if key == "volume-up" || key == "volume-down" {
			if err := p.Control(key, 0); err != nil {
				t.Fatal(err)
			}
		} else {
			send("keypress", key)
		}
		wait(key, func(s Status) bool {
			return s.Paused && s.Position == pausedAt && !s.Mute && s.Volume == want
		})
	}
	send("set_property", "volume", 55)
	send("set_property", "mute", true)
	wait("muted", func(s Status) bool { return s.Volume == 55 && s.Mute })
	checkVolume("UP", 60)
	checkVolume("DOWN", 55)
	checkVolume("volume-up", 60)
	checkVolume("volume-down", 55)
	send("keydown", "DOWN")
	wait("hold DOWN", func(s Status) bool {
		return s.Paused && s.Position == pausedAt && s.Volume <= 40
	})
	send("keyup", "DOWN")
	send("set_property", "volume", 3)
	checkVolume("DOWN", 0)
	send("set_property", "volume", 98)
	checkVolume("UP", 100)
	checkVolume("WHEEL_DOWN", 95)
}
