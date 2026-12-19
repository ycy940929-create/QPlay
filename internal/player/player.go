// Package player controls a private mpv child over a preconnected pipe.
package player

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Status struct {
	Prebuffer bool    `json:"prebuffer"`
	Position  float64 `json:"position"`
	Duration  float64 `json:"duration"`
	Buffered  float64 `json:"buffered"`
	Paused    bool    `json:"paused"`
	Buffering bool    `json:"buffering"`
	Loaded    bool    `json:"loaded"`
	Ended     bool    `json:"ended"`
	Failed    bool    `json:"failed"`
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	Codec     string  `json:"codec"`
	Volume    float64 `json:"volume"`
	Speed     float64 `json:"speed"`
	Mute      bool    `json:"mute"`
}
type Player struct {
	mu   sync.Mutex
	s    Status
	cmd  *exec.Cmd
	conn *os.File
	done chan struct{}
}

var safeName = regexp.MustCompile(`[\x00-\x1f$\x7f\x{202a}-\x{202e}\x{2066}-\x{2069}]`)

func Start(bin, url, title string, start int64) (*Player, error) {
	return startWithOptions(bin, url, title, start, nil)
}
func startWithOptions(bin, url, title string, start int64, extra []string) (*Player, error) {
	cmd := exec.Command(bin)
	conn, release, ipc, err := prepareIPC(cmd)
	if err != nil {
		return nil, errors.New("无法建立本机播放控制通道")
	}
	defer release()
	title = safeName.ReplaceAllString(title, "_")
	args := []string{"--no-config", "--load-scripts=no", "--no-ytdl", "--no-terminal", "--access-references=no", "--autoload-files=no", "--no-resume-playback", "--no-save-position-on-quit",
		"--force-window=immediate", "--autofit=85%x85%", "--hwdec=auto-safe", "--cache=yes", "--cache-secs=150", "--demuxer-max-bytes=192MiB", "--demuxer-max-back-bytes=32MiB", "--network-timeout=60", "--no-keep-open", "--idle=no", "--volume-max=100",
		"--title=" + title + "  ·  原映", "--force-media-title=" + title, ipc}
	if strings.HasPrefix(url, "http://127.0.0.1:") {
		args = append(args, "--cache-pause=yes", "--cache-pause-initial=yes", "--cache-pause-wait=6")
	}
	if skin := filepath.Join(filepath.Dir(bin), "qplay.lua"); filepath.IsAbs(bin) {
		if fi, statErr := os.Stat(skin); statErr == nil && fi.Mode().IsRegular() {
			args = append(args, "--osc=no", "--window-dragging=no", "--osd-bar=no", "--script="+skin)
		}
	}
	if start > 0 {
		args = append(args, fmt.Sprintf("--start=%d", start))
	}
	cmd.Args = append(cmd.Args, args...)
	cmd.Args = append(cmd.Args, extra...)
	cmd.Args = append(cmd.Args, "--", url)
	// The local stream must never be routed through a configured proxy.
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		cmd.Env = append(cmd.Env, v)
	}
	cmd.Env = append(cmd.Env, "NO_PROXY=localhost,127.0.0.1")
	if err = cmd.Start(); err != nil {
		conn.Close()
		return nil, errors.New("无法启动 mpv，请完整解压程序并检查 player 目录")
	}
	p := &Player{cmd: cmd, conn: conn, done: make(chan struct{})}
	go p.monitor()
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		if err != nil {
			p.s.Failed = true
		}
		p.mu.Unlock()
		_ = conn.Close()
		close(p.done)
	}()
	return p, nil
}
func (p *Player) Status() Status        { p.mu.Lock(); defer p.mu.Unlock(); return p.s }
func (p *Player) Done() <-chan struct{} { return p.done }
func (p *Player) send(args ...any) error {
	data, _ := json.Marshal(map[string]any{"command": args})
	_, err := p.conn.Write(append(data, '\n'))
	return err
}
func (p *Player) Control(action string, position float64) error {
	switch action {
	case "prebuffer":
		return p.send("script-message-to", "qplay", "prebuffer")
	case "speed":
		if position >= 0.5 && position <= 2 {
			return p.send("set_property", "speed", position)
		}
	case "volume":
		if position >= 0 && position <= 100 {
			return p.send("set_property", "volume", position)
		}
	// Invoke the named bindings directly. Without the Lua skin, plain
	// arrow keypresses would fall back to mpv's default seek commands.
	case "volume-up":
		return p.send("script-binding", "qplay/volume-up")
	case "volume-down":
		return p.send("script-binding", "qplay/volume-down")
	case "mute":
		return p.send("cycle", "mute")
	case "pause":
		return p.send("cycle", "pause")
	case "seek":
		if position >= 0 && position <= p.Status().Duration {
			return p.send("seek", position, "absolute+exact")
		}
	case "seek-back":
		return p.send("seek", -10, "relative+exact")
	case "seek-forward":
		return p.send("seek", 10, "relative+exact")
	case "audio":
		return p.send("cycle", "audio")
	case "subtitle":
		return p.send("cycle", "sub")
	case "fullscreen":
		return p.send("cycle", "fullscreen")
	}
	return errors.New("无效的播放操作")
}

// Transfer counters alone are sent to the playback overlay.
func (p *Player) Network(rate, required int64) {
	_ = p.send("script-message-to", "qplay", "transfer", fmt.Sprint(rate), fmt.Sprint(required))
}
func (p *Player) Stop() {
	select {
	case <-p.done:
		return
	default:
	}
	// Explicit IPC quit also works on Windows builds that keep reading after EOF.
	_ = p.send("quit", 0)
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}
func (p *Player) monitor() {
	for i, name := range []string{"time-pos", "duration", "pause", "paused-for-cache", "demuxer-cache-duration", "width", "height", "video-format", "volume", "speed", "mute", "user-data/qplay-prebuffer"} {
		if p.send("observe_property", i+1, name) != nil {
			return
		}
	}
	scanner := bufio.NewScanner(p.conn)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		var msg struct {
			Event, Name, Reason string
			Data                json.RawMessage
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			continue
		}
		p.mu.Lock()
		switch msg.Event {
		case "file-loaded", "playback-restart":
			p.s.Loaded = true
		case "end-file":
			if msg.Reason == "eof" {
				p.s.Ended = true
			}
			if msg.Reason == "error" {
				p.s.Failed = true
			}
		case "property-change":
			if len(msg.Data) > 0 && string(msg.Data) != "null" {
				switch msg.Name {
				case "time-pos":
					_ = json.Unmarshal(msg.Data, &p.s.Position)
					p.s.Loaded = true
				case "duration":
					_ = json.Unmarshal(msg.Data, &p.s.Duration)
				case "pause":
					_ = json.Unmarshal(msg.Data, &p.s.Paused)
				case "paused-for-cache":
					_ = json.Unmarshal(msg.Data, &p.s.Buffering)
				case "demuxer-cache-duration":
					_ = json.Unmarshal(msg.Data, &p.s.Buffered)
				case "width":
					_ = json.Unmarshal(msg.Data, &p.s.Width)
				case "height":
					_ = json.Unmarshal(msg.Data, &p.s.Height)
				case "video-format":
					_ = json.Unmarshal(msg.Data, &p.s.Codec)
				case "volume":
					_ = json.Unmarshal(msg.Data, &p.s.Volume)
				case "speed":
					_ = json.Unmarshal(msg.Data, &p.s.Speed)
				case "user-data/qplay-prebuffer":
					_ = json.Unmarshal(msg.Data, &p.s.Prebuffer)
				case "mute":
					_ = json.Unmarshal(msg.Data, &p.s.Mute)
				}
			}
		}
		p.mu.Unlock()
	}
}
