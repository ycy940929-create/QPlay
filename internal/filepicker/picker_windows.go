//go:build windows

package filepicker

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// OPENFILENAMEW from commdlg.h. The native size is 152 bytes on Win64.
type openFileName struct {
	size                                     uint32
	owner                                    windows.HWND
	instance                                 windows.Handle
	filter, customFilter                     *uint16
	maxCustomFilter, filterIndex             uint32
	file                                     *uint16
	maxFile                                  uint32
	fileTitle                                *uint16
	maxFileTitle                             uint32
	initialDir, title                        *uint16
	flags                                    uint32
	fileOffset, fileExtension                uint16
	defaultExt                               *uint16
	customData, hook, templateName, reserved uintptr
	reservedWord, flagsEx                    uint32
}

const (
	hideReadOnly       = 0x4
	noChangeDir        = 0x8
	pathMustExist      = 0x800
	fileMustExist      = 0x1000
	noNetworkButton    = 0x20000
	explorer           = 0x80000
	noDereferenceLinks = 0x100000
	dontAddToRecent    = 0x2000000
)

var dialog = windows.NewLazySystemDLL("comdlg32.dll")

// The shell and CommDlgExtendedError use state on the calling OS thread.
func beginShell() error {
	runtime.LockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(1) { // S_FALSE is also success.
		runtime.UnlockOSThread()
		return errors.New("无法初始化 Windows 文件窗口")
	}
	return nil
}

func endShell() {
	windows.CoUninitialize()
	runtime.UnlockOSThread()
}

func windowOwner() windows.HWND {
	owner := windows.GetForegroundWindow()
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(owner, &pid); err != nil || pid != uint32(os.Getpid()) {
		return 0
	}
	return owner
}

// Choose displays a single-file dialog. Cancellation returns an empty path and nil.
func Choose() (string, error) {
	if err := beginShell(); err != nil {
		return "", err
	}
	defer endShell()
	filter := utf16.Encode([]rune("视频文件\x00*." + strings.Join(extensions, ";*.") + "\x00\x00"))
	title, _ := windows.UTF16PtrFromString("原映 · 选择本地视频")
	buffer := make([]uint16, 32768)
	ofn := openFileName{
		size: uint32(unsafe.Sizeof(openFileName{})), owner: windowOwner(), title: title,
		filter: &filter[0], filterIndex: 1, file: &buffer[0], maxFile: uint32(len(buffer)),
		flags: explorer | noChangeDir | pathMustExist | fileMustExist | hideReadOnly |
			noNetworkButton | noDereferenceLinks | dontAddToRecent,
	}
	ok, _, _ := dialog.NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&ofn)))
	if ok == 0 {
		code, _, _ := dialog.NewProc("CommDlgExtendedError").Call()
		if code == 0 {
			return "", nil
		}
		return "", fmt.Errorf("无法打开 Windows 文件选择窗口（0x%X）", code)
	}
	path := windows.UTF16ToString(buffer)
	if !regularLocalVideo(path) {
		return "", errors.New("请选择本地磁盘中已下载完成的视频文件")
	}
	return path, nil
}

func regularLocalVideo(path string) bool {
	if !validVideoPath(path) {
		return false
	}
	root, _ := windows.UTF16PtrFromString(path[:3])
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_CDROM, windows.DRIVE_RAMDISK:
	default:
		return false
	}
	// Check ancestors before descending, so a directory junction or symlink
	// cannot redirect a seemingly local path to a network share.
	for i := 3; i <= len(path); i++ {
		if i != len(path) && path[i] != '\\' {
			continue
		}
		info, err := os.Lstat(path[:i])
		if err != nil {
			return false
		}
		raw, ok := info.Sys().(*syscall.Win32FileAttributeData)
		if !ok || raw.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_OFFLINE|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
			return false
		}
		if i == len(path) {
			return info.Mode().IsRegular() && info.Size() > 0
		}
		if !info.IsDir() {
			return false
		}
	}
	return false
}
