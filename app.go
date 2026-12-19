package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"local/qplay/internal/download"
	"local/qplay/internal/filepicker"
	"local/qplay/internal/player"
	"local/qplay/internal/quark"
	"local/qplay/internal/stream"
)

//go:embed ui/index.html ui/app.js ui/style.css ui/mark.svg
var assets embed.FS

type cloud interface {
	List(context.Context, string, string, string) ([]quark.Entry, error)
	Resolve(context.Context, string) (string, http.Header, error)
	LoggedIn() bool
	StartLogin(context.Context) (string, error)
	PollLogin(context.Context) (string, error)
	LoginStatus() (bool, string, string)
	Restore(context.Context) (bool, error)
	Logout() error
	Close()
}
type video struct {
	quark.Entry
	Playable bool  `json:"playable"`
	Start    int64 `json:"start"`
}
type run struct {
	entry          video
	task           *download.Task
	saved          bool
	route          string
	stream         *stream.Stream
	mpv            *player.Player
	rate, required int64
	mode           string
}

func (r *run) stats() stream.Stats {
	if r.task != nil {
		return r.task.Stats()
	}
	if r.stream == nil {
		return stream.Stats{}
	}
	return r.stream.Stats()
}
func (r *run) online() bool { return r.task != nil || r.stream != nil }
func (r *run) closeStream() {
	if r.stream != nil {
		r.stream.Close()
	}
}

type bookmark struct {
	Seconds int64 `json:"seconds"`
	At      int64 `json:"at"`
}
type app struct {
	host, secret, bin, progressFile string
	q                               cloud
	actions                         sync.Mutex
	picker                          sync.Mutex
	choose                          func() (string, error)
	mu                              sync.Mutex
	files                           map[string]video
	listed                          map[string]video
	tasks                           map[string]*download.Task
	order                           []string
	folder, folderPath, downloadDir string
	bookmarks                       map[string]bookmark
	active                          *run
	notice                          string
	closed                          bool
}
type params struct {
	Link, Passcode, Parent, ID, Action string
	Restart                            bool
	Position                           float64
}
type object = map[string]any

func token() string { var b [24]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func newApp(host, bin, dir string, q cloud) *app {
	a := &app{host: host, secret: token(), q: q, bin: bin, progressFile: filepath.Join(dir, "progress.json"), files: make(map[string]video), bookmarks: make(map[string]bookmark)}
	a.choose = filepicker.Choose
	a.loadDownloads(dir)
	if data, err := os.ReadFile(a.progressFile); err == nil {
		var m map[string]bookmark
		if json.Unmarshal(data, &m) == nil && m != nil {
			a.bookmarks = m
		}
	}
	return a
}
func playable(e quark.Entry) bool {
	if e.Dir || e.Size <= 0 {
		return false
	}
	switch strings.ToLower(filepath.Ext(e.Name)) {
	case ".mkv", ".mp4", ".m4v", ".mov", ".avi", ".mpg", ".mpeg", ".ts", ".m2ts", ".mts", ".webm", ".flv", ".wmv", ".rmvb", ".3gp", ".vob", ".ogv", ".mxf", ".hevc", ".h265", ".h264", ".mka", ".mp3", ".aac", ".flac", ".wav", ".m4a":
		return true
	}
	return false
}
func (a *app) saveLocked() error {
	for len(a.bookmarks) > 500 {
		var oldest string
		for k, v := range a.bookmarks {
			if oldest == "" || v.At < a.bookmarks[oldest].At {
				oldest = k
			}
		}
		delete(a.bookmarks, oldest)
	}
	data, err := json.Marshal(a.bookmarks)
	if err != nil {
		return err
	}
	tmp := a.progressFile + "." + token()
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err = os.Rename(tmp, a.progressFile); err != nil {
		os.Remove(tmp)
	}
	return err
}
func (a *app) recordLocked(r *run) {
	s := r.mpv.Status()
	if !s.Loaded {
		return
	}
	dur := s.Duration
	if dur <= 0 {
		dur = float64(r.entry.Duration)
	}
	if s.Ended || s.Position < 4 || (dur > 0 && s.Position > dur-3) {
		delete(a.bookmarks, r.entry.ID)
	} else {
		a.bookmarks[r.entry.ID] = bookmark{int64(s.Position), time.Now().Unix()}
	}
	if a.saveLocked() != nil {
		a.notice = "无法保存进度，请检查本机用户目录的写入权限"
	}
}
func (a *app) watch(r *run) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	previous := time.Now()
	saved := previous
	var lastBytes int64
	var samples [4]int64
	var index int
	for {
		done := false
		select {
		case <-r.mpv.Done():
			done = true
		case <-t.C:
		}
		now := time.Now()
		if !done && r.stream != nil {
			n := r.stats().Bytes
			samples[index%len(samples)] = int64(float64(n-lastBytes) / now.Sub(previous).Seconds())
			index++
			previous, lastBytes = now, n
		}
		a.mu.Lock()
		if a.active != r {
			a.mu.Unlock()
			return
		}
		if done || now.Sub(saved) >= 10*time.Second {
			a.recordLocked(r)
			saved = now
		}
		if !done && r.task != nil {
			r.rate = r.task.Info().Rate
		}
		if !done && r.stream != nil {
			var total int64
			for _, v := range samples {
				total += v
			}
			r.rate = total / int64(min(index, len(samples)))
		}
		if done {
			a.active = nil
			s := r.mpv.Status()
			if s.Failed || !s.Loaded {
				a.notice = r.stats().LastError
				if !r.online() {
					a.notice = "无法打开本地原片，请确认视频已完整下载且可以读取"
				}
				if a.notice == "" {
					a.notice = "播放器未能打开原片，请确认文件格式和账号权限后重试"
				}
			}
		}
		a.mu.Unlock()
		if done {
			r.closeStream()
			return
		}
		if r.online() {
			r.mpv.Network(r.rate, r.required)
		}
	}
}
func (a *app) stop() {
	a.mu.Lock()
	r := a.active
	if r != nil {
		a.active = nil
		a.recordLocked(r)
	}
	a.mu.Unlock()
	if r != nil {
		r.closeStream()
		r.mpv.Stop()
	}
}
func (a *app) close() {
	a.actions.Lock()
	defer a.actions.Unlock()
	a.closed = true
	a.stop()
	a.pauseDownloads()
	a.q.Close()
}
func (a *app) play(ctx context.Context, p params) (object, error) {
	a.mu.Lock()
	file, ok := a.files[p.ID]
	a.mu.Unlock()
	if !ok || !file.Playable {
		return nil, errors.New("请先选择分享中的视频文件")
	}
	if !a.q.LoggedIn() {
		return nil, quark.ErrLogin
	}
	if fi, err := os.Stat(a.bin); err != nil || fi.IsDir() {
		return nil, errors.New("找不到 player/mpv.exe，请将整个压缩包解压后再启动")
	}
	resolve, err := a.source(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	upstream := stream.New(file.Size, resolve)
	route := "/media/" + token() + strings.ToLower(filepath.Ext(file.Name))
	r := &run{entry: file, route: route, stream: upstream, mode: "pipeline"}
	upstream.SetMode(r.mode)
	if file.Duration > 0 {
		r.required = file.Size / file.Duration
		upstream.SetTargetRate(r.required + r.required/2)
	}
	return a.startRun(r, "http://"+a.host+route, p.Restart)
}

// A local path can come only from an interactive, native file selection.
// No HTTP request parameter is interpreted as a path.
func (a *app) openLocal(ctx context.Context) (object, error) {
	if !a.picker.TryLock() {
		return nil, errors.New("请先完成当前文件选择")
	}
	defer a.picker.Unlock()
	path, err := a.choose()
	if err != nil {
		return nil, err
	}
	if path == "" {
		return object{"cancelled": true}, nil
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("本地文件无法读取，请重新选择")
	}
	sum := sha256.Sum256([]byte("local\x00" + path + "\x00" + strconv.FormatInt(info.Size(), 10)))
	e := quark.Entry{ID: hex.EncodeToString(sum[:12]), Name: info.Name(), Size: info.Size()}
	if !playable(e) {
		return nil, errors.New("请选择已下载完成的视频文件")
	}
	a.actions.Lock()
	defer a.actions.Unlock()
	if a.closed || ctx.Err() != nil {
		return nil, errors.New("播放请求已取消")
	}
	return a.startRun(&run{entry: video{Entry: e, Playable: true}}, path, false)
}

func (a *app) startRun(r *run, source string, restart bool) (object, error) {
	file := r.entry
	a.stop()
	a.mu.Lock()
	pos := a.bookmarks[file.ID].Seconds
	if restart || pos < 0 || (file.Duration > 0 && pos >= file.Duration-3) {
		pos = 0
	}
	a.notice = ""
	// New media requests block on this lock until the player has been published.
	var err error
	r.mpv, err = player.Start(a.bin, source, file.Name, pos)
	if err == nil {
		a.active = r
	}
	a.mu.Unlock()
	if err != nil {
		r.closeStream()
		return nil, err
	}
	go a.watch(r)
	return object{"id": file.ID}, nil
}
func (a *app) status() object {
	a.mu.Lock()
	defer a.mu.Unlock()
	logged, state, notice := a.q.LoginStatus()
	if a.notice != "" {
		notice = a.notice
	}
	out := object{"logged": logged, "sessionState": state, "notice": notice, "downloads": a.downloadStatusLocked(), "folder": a.folder}
	if r := a.active; r != nil {
		st := r.stats()
		out["now"] = object{"file": r.entry, "state": r.mpv.Status(), "cached": st.Cached, "bytes": st.Bytes, "delivered": st.Delivered, "http": st.HTTP, "warning": st.LastError, "local": !r.online(), "download": r.saved, "rate": r.rate, "required": r.required, "mode": r.mode, "active": st.Active, "span": st.Span}
	}
	starts := map[string]int64{}
	for k := range a.files {
		if h, ok := a.bookmarks[k]; ok {
			starts[k] = h.Seconds
		}
	}
	for k := range a.tasks {
		if h, ok := a.bookmarks[k]; ok {
			starts[k] = h.Seconds
		}
	}
	out["starts"] = starts
	return out
}
func (a *app) api(ctx context.Context, op string, p params) (any, error) {
	if op == "folder" {
		return a.selectFolder(ctx)
	}
	if op == "local" {
		return a.openLocal(ctx)
	}
	if op == "restore" {
		logged, err := a.q.Restore(ctx)
		return object{"logged": logged}, err
	}
	if op == "status" {
		return a.status(), nil
	}
	if op == "list" {
		rows, err := a.q.List(ctx, p.Link, p.Passcode, p.Parent)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.files = make(map[string]video, len(rows))
		out := make([]video, 0, len(rows))
		for _, e := range rows {
			v := video{e, playable(e), a.bookmarks[e.ID].Seconds}
			a.files[v.ID] = v
			a.listed[v.ID] = v
			out = append(out, v)
		}
		return object{"items": out}, nil
	}
	a.actions.Lock()
	defer a.actions.Unlock()
	if a.closed {
		return nil, errors.New("程序已退出")
	}
	switch op {
	case "login":
		png, err := a.q.StartLogin(ctx)
		return object{"qr": png}, err
	case "poll":
		v, err := a.q.PollLogin(ctx)
		return object{"state": v}, err
	case "logout":
		a.stop()
		a.pauseDownloads()
		if err := a.q.Logout(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		clear(a.files)
		clear(a.listed)
		a.notice = ""
		a.mu.Unlock()
	case "download":
		return a.download(ctx, p, true)
	case "task":
		return a.taskAction(ctx, p)
	case "exit":
		return object{"ok": true}, nil
	case "play":
		return a.play(ctx, p)
	case "stop":
		a.stop()
	case "netmode":
		a.mu.Lock()
		defer a.mu.Unlock()
		r := a.active
		if r == nil || r.stream == nil || r.entry.ID != p.ID {
			return nil, errors.New("请先播放网盘视频")
		}
		switch p.Action {
		case "pipeline", "auto", "short", "steady":
			r.stream.SetMode(p.Action)
			r.mode = p.Action
		default:
			return nil, errors.New("无效的预读方式")
		}
	case "control":
		a.mu.Lock()
		r := a.active
		a.mu.Unlock()
		// Ignore a queued shortcut if its video has closed or been replaced.
		if p.ID != "" && (r == nil || p.ID != r.entry.ID) {
			break
		}
		if r == nil || r.mpv.Control(p.Action, p.Position) != nil {
			return nil, errors.New("无法控制当前播放，请确认播放窗口仍在运行")
		}
	case "dismiss":
		a.mu.Lock()
		a.notice = ""
		a.mu.Unlock()
	case "clear":
		a.mu.Lock()
		clear(a.bookmarks)
		err := a.saveLocked()
		a.mu.Unlock()
		if err != nil {
			return nil, errors.New("无法清除进度文件")
		}
	default:
		return nil, errors.New("操作不存在")
	}
	return object{"ok": true}, nil
}
func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if r.Host != a.host || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+a.host) {
		http.NotFound(w, r)
		return
	}
	path := r.URL.Path
	if strings.HasPrefix(path, "/media/") {
		a.mu.Lock()
		cur := a.active
		a.mu.Unlock()
		if cur == nil || !cur.online() || path != cur.route {
			http.NotFound(w, r)
			return
		}
		if cur.task != nil {
			cur.task.ServeHTTP(w, r)
			return
		}
		cur.stream.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(path, "/api/") {
		if r.Method != "POST" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-QPlay")), []byte(a.secret)) != 1 {
			http.NotFound(w, r)
			return
		}
		var p params
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "请求格式无效", 400)
			return
		}
		requestTime := 60 * time.Second
		if path == "/api/local" || path == "/api/folder" {
			requestTime = 15 * time.Minute
		}
		ctx, cancel := context.WithTimeout(r.Context(), requestTime)
		defer cancel()
		out, err := a.api(ctx, strings.TrimPrefix(path, "/api/"), p)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err != nil {
			code := "error"
			if errors.Is(err, quark.ErrLogin) {
				code = "login"
			}
			if errors.Is(err, quark.ErrPasscode) {
				code = "passcode"
			}
			out = object{"error": err.Error(), "code": code}
			w.WriteHeader(400)
		}
		_ = json.NewEncoder(w).Encode(out)
		if path == "/api/exit" && err == nil {
			_ = http.NewResponseController(w).Flush()
			requestExit()
		}
		return
	}
	typ := map[string]string{"/": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/style.css": "text/css; charset=utf-8", "/mark.svg": "image/svg+xml"}[path]
	if typ == "" || r.Method != "GET" {
		http.NotFound(w, r)
		return
	}
	if path == "/" {
		path = "/index.html"
	}
	data, err := assets.ReadFile("ui" + path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", typ)
	_, _ = w.Write(data)
}
