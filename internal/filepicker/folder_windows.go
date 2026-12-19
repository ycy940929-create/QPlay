//go:build windows

package filepicker

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	createInstance      = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	clsidFileOpenDialog = windows.GUID{Data1: 0xdc1c5a9c, Data2: 0xe88a, Data3: 0x4dde, Data4: [8]byte{0xa5, 0xa1, 0x60, 0xf8, 0x2a, 0x20, 0xae, 0xf7}}
	iidFileOpenDialog   = windows.GUID{Data1: 0xd57c7288, Data2: 0xd4ad, Data3: 0x4768, Data4: [8]byte{0xbe, 0x02, 0x9d, 0x96, 0x95, 0x32, 0xd9, 0x60}}
)

// The portions of IFileOpenDialog and IShellItem used here, in shobjidl.h order.
type fileOpenDialog struct {
	vtable *struct {
		queryInterface, addRef, release, show        uintptr
		_                                            [5]uintptr
		setOptions, getOptions                       uintptr
		_                                            [6]uintptr
		setTitle, setOKText, setNameLabel, getResult uintptr
	}
}

type shellItem struct {
	vtable *struct {
		queryInterface, addRef, release, bindToHandler, getParent, getDisplayName uintptr
	}
}

// Folder prompts for one filesystem directory. Cancelling returns "", nil.
func Folder() (string, error) {
	if err := beginShell(); err != nil {
		return "", err
	}
	defer endShell()
	const (
		inProcServer       = 1
		fosPickFolders     = 0x20
		fosForceFilesystem = 0x40
		sigdnFileSysPath   = 0x80058000
		cancelled          = 0x800704c7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)
	)
	unavailable := errors.New("无法打开 Windows 文件夹选择窗口")
	var d *fileOpenDialog
	hr, _, _ := createInstance.Call(uintptr(unsafe.Pointer(&clsidFileOpenDialog)), 0, inProcServer,
		uintptr(unsafe.Pointer(&iidFileOpenDialog)), uintptr(unsafe.Pointer(&d)))
	if int32(hr) < 0 || d == nil {
		return "", unavailable
	}
	self := uintptr(unsafe.Pointer(d))
	defer syscall.SyscallN(d.vtable.release, self)

	var options uint32
	hr, _, _ = syscall.SyscallN(d.vtable.getOptions, self, uintptr(unsafe.Pointer(&options)))
	if int32(hr) < 0 {
		return "", unavailable
	}
	options |= fosPickFolders | fosForceFilesystem | noChangeDir | pathMustExist | dontAddToRecent
	hr, _, _ = syscall.SyscallN(d.vtable.setOptions, self, uintptr(options))
	if int32(hr) < 0 {
		return "", unavailable
	}
	title, _ := windows.UTF16PtrFromString("原映 · 选择下载文件夹")
	syscall.SyscallN(d.vtable.setTitle, self, uintptr(unsafe.Pointer(title)))
	hr, _, _ = syscall.SyscallN(d.vtable.show, self, uintptr(windowOwner()))
	if uint32(hr) == cancelled {
		return "", nil
	}
	if int32(hr) < 0 {
		return "", unavailable
	}

	var item *shellItem
	hr, _, _ = syscall.SyscallN(d.vtable.getResult, self, uintptr(unsafe.Pointer(&item)))
	if int32(hr) < 0 || item == nil {
		return "", errors.New("无法读取选择的文件夹")
	}
	defer syscall.SyscallN(item.vtable.release, uintptr(unsafe.Pointer(item)))
	var name *uint16
	hr, _, _ = syscall.SyscallN(item.vtable.getDisplayName, uintptr(unsafe.Pointer(item)), sigdnFileSysPath, uintptr(unsafe.Pointer(&name)))
	if int32(hr) < 0 || name == nil {
		return "", errors.New("请选择磁盘上的文件夹")
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(name))
	return directory(windows.UTF16PtrToString(name))
}

func directory(path string) (string, error) {
	if filepath.IsAbs(path) {
		dir := filepath.Clean(path)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, nil
		}
	}
	return "", errors.New("下载文件夹不存在或无法访问")
}

// OpenDir asks Explorer to open a directory without constructing a command line.
func OpenDir(path string) error {
	dir, err := directory(path)
	if err != nil {
		return err
	}
	if err = beginShell(); err != nil {
		return err
	}
	defer endShell()
	verb, _ := windows.UTF16PtrFromString("explore")
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil || windows.ShellExecute(windows.Handle(windowOwner()), verb, name, nil, nil, windows.SW_SHOWNORMAL) != nil {
		return errors.New("无法在资源管理器中打开下载文件夹")
	}
	return nil
}
