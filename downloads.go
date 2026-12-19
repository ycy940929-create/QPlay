package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"local/qplay/internal/download"
	"local/qplay/internal/filepicker"
	"local/qplay/internal/quark"
	"local/qplay/internal/stream"
)

func (a *app) loadDownloads(dir string) {
	a.downloadDir = filepath.Join(dir, "transfers")
	a.folderPath = filepath.Join(dir, "download-folder.txt")
	a.folder = filepath.Join(dir, "Downloads")
	if home, err := os.UserHomeDir(); err == nil {
		a.folder = filepath.Join(home, "Downloads", "QPlay")
	}
	if data, e := os.ReadFile(a.folderPath); e == nil && filepath.IsAbs(string(data)) {
		a.folder = string(data)
	}
	a.tasks = make(map[string]*download.Task)
	a.listed = make(map[string]video)
	for _, t := range download.Load(a.downloadDir) {
		e := t.Entry()
		if playable(e) {
			a.tasks[e.ID] = t
			a.order = append(a.order, e.ID)
		}
	}
}

func (a *app) downloading() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range a.tasks {
		if t.Info().State == download.Running {
			return true
		}
	}
	return false
}

func (a *app) pauseDownloads() {
	a.mu.Lock()
	var wg sync.WaitGroup
	for _, t := range a.tasks {
		wg.Go(t.Pause)
	}
	a.mu.Unlock()
	wg.Wait()
}

func (a *app) downloadStatusLocked() []download.Info {
	list := make([]download.Info, 0, len(a.tasks))
	for _, id := range a.order {
		t := a.tasks[id]
		i := t.Info()
		v, ok := a.listed[id]
		i.Available = ok && i.Size == v.Size
		i.Start = a.bookmarks[id].Seconds
		list = append(list, i)
	}
	return list
}

func (a *app) selectFolder(ctx context.Context) (object, error) {
	if !a.picker.TryLock() {
		return nil, errors.New("请先完成当前文件选择")
	}
	defer a.picker.Unlock()
	folder, err := filepicker.Folder()
	if err != nil {
		return nil, err
	}
	if folder == "" {
		return object{"cancelled": true}, nil
	}
	a.actions.Lock()
	defer a.actions.Unlock()
	if ctx.Err() != nil || a.closed {
		return nil, errors.New("已取消目录选择")
	}
	st, err := os.Stat(folder)
	if err != nil || !st.IsDir() || !filepath.IsAbs(folder) {
		return nil, errors.New("无法打开所选文件夹")
	}
	if err = download.AtomicWrite(a.folderPath, []byte(folder)); err != nil {
		return nil, errors.New("无法保存下载目录设置")
	}
	a.mu.Lock()
	a.folder = folder
	a.mu.Unlock()
	return object{"folder": folder}, nil
}

func (a *app) getTask(id string) *download.Task {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tasks[id]
}

// Signed links and account sessions never enter a download record. A resumed
// transfer obtains a fresh authorized source from the current share listing.
func (a *app) source(ctx context.Context, id string) (func(context.Context) (string, http.Header, error), error) {
	if !a.q.LoggedIn() {
		return nil, quark.ErrLogin
	}
	raw, h, err := a.q.Resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, errors.New("读取请求已取消")
	}
	first := true
	return func(c context.Context) (string, http.Header, error) {
		if first {
			first = false
			return raw, h, nil
		}
		return a.q.Resolve(c, id)
	}, nil
}

func (a *app) download(ctx context.Context, p params, play bool) (object, error) {
	a.mu.Lock()
	t := a.tasks[p.ID]
	v, known := a.listed[p.ID]
	folder := a.folder
	a.mu.Unlock()
	var state string
	if t != nil {
		state = t.Info().State
		if state == download.Complete {
			if !play {
				return object{"id": p.ID}, nil
			}
			path, err := t.LocalPath()
			if err != nil {
				return nil, err
			}
			return a.startRun(&run{entry: video{Entry: t.Entry(), Playable: true}, saved: true}, path, p.Restart)
		}
		if state == download.Running {
			v = video{Entry: t.Entry(), Playable: true}
			known = true
		}
	}
	if !known || !v.Playable {
		return nil, errors.New("请先重新解析原分享链接，再继续下载")
	}
	if t != nil && (v.Size != t.Entry().Size || v.Name != t.Entry().Name) {
		return nil, errors.New("原文件信息已变化，已保留下载进度，请检查分享")
	}
	if state != download.Running {
		resolve, err := a.source(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if t == nil {
			t, err = download.Create(a.downloadDir, folder, v.Entry)
			if err != nil {
				return nil, err
			}
			a.mu.Lock()
			a.tasks[p.ID] = t
			a.order = append([]string{p.ID}, a.order...)
			a.mu.Unlock()
		}
		if err = t.Start(stream.NewDownload(v.Size, resolve)); err != nil {
			return nil, err
		}
	}
	if !play {
		return object{"id": p.ID}, nil
	}
	route := "/media/" + token() + strings.ToLower(filepath.Ext(v.Name))
	r := &run{entry: v, route: route, task: t, saved: true, mode: "pipeline"}
	if v.Duration > 0 {
		r.required = v.Size / v.Duration
	}
	return a.startRun(r, "http://"+a.host+route, p.Restart)
}

func (a *app) taskAction(ctx context.Context, p params) (object, error) {
	t := a.getTask(p.ID)
	if t == nil {
		return nil, errors.New("未找到下载任务")
	}
	info := t.Info()
	switch p.Action {
	case "pause":
		t.Pause()
	case "resume":
		return a.download(ctx, p, false)
	case "open":
		if err := filepicker.OpenDir(info.Folder); err != nil {
			return nil, err
		}
	case "cancel", "forget":
		if (p.Action == "forget") != (info.State == download.Complete) {
			return nil, errors.New("下载状态已更新，请刷新任务列表")
		}
		a.mu.Lock()
		playing := a.active != nil && a.active.task == t
		a.mu.Unlock()
		if playing {
			a.stop()
		}
		if err := t.Remove(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		delete(a.tasks, p.ID)
		for i, id := range a.order {
			if id == p.ID {
				a.order = append(a.order[:i], a.order[i+1:]...)
				break
			}
		}
		a.mu.Unlock()
	default:
		return nil, errors.New("无效的下载操作")
	}
	return object{"ok": true}, nil
}
