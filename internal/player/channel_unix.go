//go:build !windows

package player

import (
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
)

func prepareIPC(cmd *exec.Cmd) (*os.File, func(), string, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, "", err
	}
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	child := os.NewFile(uintptr(fds[1]), "mpv-child")
	cmd.ExtraFiles = []*os.File{child}
	return os.NewFile(uintptr(fds[0]), "mpv-control"), func() { child.Close() }, "--input-ipc-client=fd://3", nil
}
