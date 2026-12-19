//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

// One named auto-reset event elects a single writer and signals it on relaunch.
// A signal delivered while WebView2 starts is retained until watch begins.
type desktopInstance struct {
	wake windows.Handle
	done chan struct{}
}

func startInstance() (*desktopInstance, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, errors.New("无法识别当前 Windows 用户")
	}
	// Keep 2.x separate from older versions, other users and other logon sessions.
	return claimInstance("Local\\QPlay.Desktop.v2." + user.User.Sid.String())
}

func claimInstance(name string) (*desktopInstance, error) {
	key, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	event, err := windows.CreateEvent(nil, 0, 0, key)
	if err == windows.ERROR_ALREADY_EXISTS {
		defer windows.CloseHandle(event)
		if windows.SetEvent(event) != nil {
			return nil, errors.New("无法显示已运行的原映窗口")
		}
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("无法确认原映是否已运行，请检查其他窗口")
	}
	return &desktopInstance{wake: event}, nil
}

func (i *desktopInstance) watch(t *taskTray) {
	i.done = make(chan struct{})
	go func() {
		defer close(i.done)
		for {
			if _, err := windows.WaitForSingleObject(i.wake, windows.INFINITE); err != nil || mainTray.Load() != t {
				return
			}
			postMessage.Call(t.hwnd, wmRestore, 0, 0)
		}
	}()
}

func (i *desktopInstance) close() {
	if i.done != nil {
		// display has detached the tray. Wake the waiter before closing its handle.
		windows.SetEvent(i.wake)
		<-i.done
	}
	windows.CloseHandle(i.wake)
}
