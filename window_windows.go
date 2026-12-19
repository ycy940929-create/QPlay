//go:build windows

package main

import (
	"errors"
	"path/filepath"
	"unsafe"

	webview "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

func engine(root string) string { return filepath.Join(root, "player", "mpv.exe") }

var user32 = windows.NewLazySystemDLL("user32.dll")

func report(msg string) {
	m, _ := windows.UTF16PtrFromString(msg)
	title, _ := windows.UTF16PtrFromString("原映  QPlay")
	user32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(title)), 0x10)
}
func (instance *desktopInstance) display(address, dir string, downloading func() bool) error {
	if v, e := webviewloader.GetInstalledVersion(); e != nil || v == "" {
		return errors.New("请先安装 Microsoft Edge WebView2 Runtime，再打开原映。下载地址见使用说明。")
	}
	metrics := user32.NewProc("GetSystemMetrics")
	x, _, _ := metrics.Call(0)
	y, _, _ := metrics.Call(1)
	scale := uint(96)
	dpi := user32.NewProc("GetDpiForSystem")
	if dpi.Find() == nil {
		if d, _, _ := dpi.Call(); d > 0 {
			scale = uint(d)
		}
	}
	w := webview.NewWithOptions(webview.WebViewOptions{
		AutoFocus: true, DataPath: filepath.Join(dir, "WebView-v2"),
		WindowOptions: webview.WindowOptions{Title: "原映  ·  QPlay", IconId: 1, Width: min(1000*scale/96, uint(x)*95/100), Height: min(725*scale/96, uint(y)*9/10), Center: true},
	})
	if w == nil {
		return errors.New("播放器窗口创建失败，请检查 WebView2 安装情况")
	}
	defer w.Destroy()
	tray, err := attachTray(uintptr(w.Window()), downloading)
	if err != nil {
		return err
	}
	defer tray.detach()
	instance.watch(tray)
	w.SetSize(560, 460, webview.HintMin)
	w.Navigate(address)
	w.Run()
	return nil
}
