//go:build windows

package main

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestTrayIconLayout(t *testing.T) {
	size := uintptr(956)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		size = 976
	}
	if got := unsafe.Sizeof(notifyIconData{}); got != size {
		t.Fatalf("NOTIFYICONDATAW size %d, expected %d", got, size)
	}
}

func TestRelaunchSignalsOnlyFirstInstance(t *testing.T) {
	key := fmt.Sprintf("Local\\QPlay.test.%d", os.Getpid())
	func() {
		first, err := claimInstance(key)
		if first == nil || err != nil {
			t.Fatalf("could not claim first instance: %v", err)
		}
		defer first.close()
		second, err := claimInstance(key)
		if second != nil || err != nil {
			t.Fatalf("duplicate application not redirected to original: %v", err)
		}
		// A launch which preceded creation of the UI is retained exactly once.
		for _, want := range []uint32{windows.WAIT_OBJECT_0, uint32(windows.WAIT_TIMEOUT)} {
			if got, err := windows.WaitForSingleObject(first.wake, 0); err != nil || got != want {
				t.Fatalf("event status %d, %v, expected %d", got, err, want)
			}
		}
	}()
	reopened, err := claimInstance(key)
	if reopened == nil || err != nil {
		t.Fatalf("relaunch after shutdown blocked: %v", err)
	}
	reopened.close()
}

// Use a message-only window to exercise the actual native subclass without
// launching WebView2, touching Explorer or putting anything on the desktop.
func TestTrayCloseAndExplicitExit(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, explicit := range []bool{false, true} {
		func() {
			class, _ := windows.UTF16PtrFromString("STATIC")
			hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)),
				0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0) // HWND_MESSAGE
			if hwnd == 0 {
				t.Fatal(err)
			}
			defer user32.NewProc("DestroyWindow").Call(hwnd)
			active := true
			tray, err := attachTray(hwnd, func() bool { return active })
			if err != nil {
				t.Fatal(err)
			}
			defer tray.detach()
			send := user32.NewProc("SendMessageW")
			tray.visible = true // Simulate an already registered icon.
			send.Call(hwnd, wmClose, 0, 0)
			tray.visible = false
			if mainTray.Load() != tray {
				t.Fatal("close interrupted an active transfer")
			}
			if explicit {
				send.Call(hwnd, wmExit, 0, 0)
			} else {
				active = false
				send.Call(hwnd, wmClose, 0, 0)
			}
			if mainTray.Load() != nil {
				t.Fatal("window was not removed on exit")
			}
		}()
	}
}
