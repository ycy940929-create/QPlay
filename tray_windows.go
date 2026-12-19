//go:build windows

package main

import (
	"errors"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmClose     = 0x0010
	wmNCDestroy = 0x0082
	wmTray      = 0x8000 + 41 // WM_APP itself is used by WebView2.
	wmExit      = 0x8000 + 42
	wmRestore   = 0x8000 + 43

	nimAdd        = 0
	nimDelete     = 2
	nimSetVersion = 4
	nifMessage    = 1
	nifIcon       = 2
	nifTip        = 4
	nifShowTip    = 0x80
	trayID        = 1
)

var (
	comctl32          = windows.NewLazySystemDLL("comctl32.dll")
	defSubclassProc   = comctl32.NewProc("DefSubclassProc")
	setWindowSubclass = comctl32.NewProc("SetWindowSubclass")
	removeSubclass    = comctl32.NewProc("RemoveWindowSubclass")
	notifyIcon        = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
	showWindow        = user32.NewProc("ShowWindow")
	postMessage       = user32.NewProc("PostMessageW")
	setForeground     = user32.NewProc("SetForegroundWindow")
	mainTray          atomic.Pointer[taskTray]
)

// NOTIFYICONDATAW, including the padding required by native HWND and HICON.
type notifyIconData struct {
	size               uint32
	hwnd               uintptr
	id, flags, message uint32
	icon               uintptr
	tip                [128]uint16
	state, stateMask   uint32
	info               [256]uint16
	version            uint32
	infoTitle          [64]uint16
	infoFlags          uint32
	guid               windows.GUID
	balloonIcon        uintptr
}

// Only the UI thread modifies tray state. HTTP handlers request an explicit
// exit by posting a message to the window rather than terminating their thread.
type taskTray struct {
	hwnd, callback, taskbarCreated uintptr
	downloading                    func() bool
	visible                        bool
}

func requestExit() {
	if t := mainTray.Load(); t != nil {
		postMessage.Call(t.hwnd, wmExit, 0, 0)
	}
}

func attachTray(hwnd uintptr, downloading func() bool) (*taskTray, error) {
	name, _ := windows.UTF16PtrFromString("TaskbarCreated")
	created, _, _ := user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(name)))
	t := &taskTray{hwnd: hwnd, callback: windows.NewCallback(trayWindowProc), taskbarCreated: created, downloading: downloading}
	if ok, _, _ := setWindowSubclass.Call(hwnd, t.callback, trayID, 0); ok == 0 {
		return nil, errors.New("无法初始化原映窗口的托盘菜单")
	}
	mainTray.Store(t)
	return t, nil
}

func (t *taskTray) detach() {
	if mainTray.CompareAndSwap(t, nil) {
		t.remove()
		removeSubclass.Call(t.hwnd, t.callback, trayID)
	}
}

func trayWindowProc(hwnd, msg, wp, lp, id, ref uintptr) uintptr {
	if t := mainTray.Load(); t != nil && t.hwnd == hwnd {
		switch msg {
		case wmClose:
			if t.downloading() {
				// Keep a usable taskbar button if Explorer is unavailable.
				if t.visible || t.add() {
					showWindow.Call(hwnd, windows.SW_HIDE)
				} else {
					showWindow.Call(hwnd, windows.SW_MINIMIZE)
				}
				return 0
			}
		case wmRestore:
			t.restore()
			return 0
		case wmExit:
			// WM_DESTROY is handled by WebView2's original window procedure.
			// Its event loop returns and runApp closes the server and app.
			user32.NewProc("DestroyWindow").Call(hwnd)
			return 0
		case wmNCDestroy:
			t.detach()
		case wmTray:
			if t.visible {
				switch uint16(lp) {
				case 0x0202, 0x0400, 0x0401: // WM_LBUTTONUP, NIN_SELECT, NIN_KEYSELECT
					t.restore()
				case 0x0205, 0x007b: // WM_RBUTTONUP, WM_CONTEXTMENU
					t.menu()
				}
			}
			return 0
		case t.taskbarCreated:
			// Explorer recreated its notification area and discarded our icon.
			if msg != 0 && t.visible && !t.add() {
				t.restore()
			}
		}
	}
	result, _, _ := defSubclassProc.Call(hwnd, msg, wp, lp)
	return result
}

func (t *taskTray) add() bool {
	var module windows.Handle
	_ = windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &module)
	loadIcon := user32.NewProc("LoadIconW")
	icon, _, _ := loadIcon.Call(uintptr(module), 1)
	if icon == 0 {
		icon, _, _ = loadIcon.Call(0, 32512) // IDI_APPLICATION for development builds
	}
	d := notifyIconData{
		size: uint32(unsafe.Sizeof(notifyIconData{})), hwnd: t.hwnd, id: trayID,
		icon: icon, flags: nifMessage | nifIcon | nifTip | nifShowTip, message: wmTray,
	}
	tip, _ := windows.UTF16FromString("原映  ·  单击显示窗口，右键打开菜单")
	copy(d.tip[:], tip)
	ok, _, _ := notifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&d)))
	if ok == 0 {
		return false
	}
	t.visible = true
	d.version = 4 // Enable standard keyboard and context menu events.
	notifyIcon.Call(nimSetVersion, uintptr(unsafe.Pointer(&d)))
	return true
}

func (t *taskTray) remove() {
	if t.visible {
		t.visible = false
		d := notifyIconData{size: uint32(unsafe.Sizeof(notifyIconData{})), hwnd: t.hwnd, id: trayID}
		notifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
	}
}

func (t *taskTray) restore() {
	t.remove()
	if minimized, _, _ := user32.NewProc("IsIconic").Call(t.hwnd); minimized != 0 {
		showWindow.Call(t.hwnd, windows.SW_RESTORE)
	} else {
		showWindow.Call(t.hwnd, windows.SW_SHOW)
	}
	setForeground.Call(t.hwnd)
}

func (t *taskTray) menu() {
	const (
		showID = 1
		exitID = 2
		// TPM_RIGHTBUTTON | TPM_NONOTIFY | TPM_RETURNCMD
		menuFlags = 0x0002 | 0x0080 | 0x0100
	)
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		t.restore()
		return
	}
	defer user32.NewProc("DestroyMenu").Call(menu)
	add := user32.NewProc("AppendMenuW")
	for i, label := range []string{"显示原映", "退出原映"} {
		title, _ := windows.UTF16PtrFromString(label)
		add.Call(menu, 0, uintptr(i+1), uintptr(unsafe.Pointer(title)))
	}
	var pt struct{ x, y int32 }
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	setForeground.Call(t.hwnd)
	command, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, menuFlags, uintptr(pt.x), uintptr(pt.y), 0, t.hwnd, 0)
	postMessage.Call(t.hwnd, 0, 0, 0) // WM_NULL dismisses the menu on outside clicks.
	switch command {
	case showID:
		t.restore()
	case exitID:
		requestExit()
	}
}
