//go:build windows

package player

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Pre-connect an anonymous, one-instance pipe before starting mpv. Only the
// child inherits the server end. No IPC endpoint remains open for new clients.
func prepareIPC(cmd *exec.Cmd) (client *os.File, closeChild func(), argument string, err error) {
	b := make([]byte, 16)
	rand.Read(b)
	name, _ := windows.UTF16PtrFromString(`\\.\pipe\QPlay-` + hex.EncodeToString(b))
	server, e := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE, windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 65536, 65536, 0, nil)
	if e != nil {
		return nil, nil, "", e
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(server)
		}
	}()
	peer, e := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if e != nil {
		return nil, nil, "", e
	}
	if e = windows.SetHandleInformation(server, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); e != nil {
		windows.CloseHandle(peer)
		return nil, nil, "", e
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(server)}, CreationFlags: windows.CREATE_NO_WINDOW}
	return os.NewFile(uintptr(peer), "mpv-control"), func() { windows.CloseHandle(server) }, fmt.Sprintf("--input-ipc-client=handle://%d", server), nil
}
