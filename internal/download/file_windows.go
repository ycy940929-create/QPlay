package download

import (
	"golang.org/x/sys/windows"
	"os"
)

func sparse(f *os.File) {
	var n uint32
	// A seek to the MKV index can reach the end of a multi-GB video first.
	_ = windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &n, nil)
}
func publishFile(src, dst string) error {
	from, e := windows.UTF16PtrFromString(src)
	if e != nil {
		return e
	}
	to, e := windows.UTF16PtrFromString(dst)
	if e != nil {
		return e
	}
	return windows.MoveFile(from, to)
}
