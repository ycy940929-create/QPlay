package quark

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	maxSessionBytes = 1 << 20
	maxVaultBytes   = maxSessionBytes + (64 << 10)
)

var (
	errVaultData  = errors.New("无法读取本机登录凭据，请重新登录")
	errVaultSave  = errors.New("无法保存本机登录凭据")
	errVaultClear = errors.New("无法删除本机登录凭据")
)

type windowsVault struct {
	mu   sync.Mutex
	path string
}

func newSessionVault(dir string) sessionVault {
	if dir == "" {
		return nil
	}
	return &windowsVault{path: filepath.Join(dir, "session.dat")}
}

// Omitting CRYPTPROTECT_LOCAL_MACHINE keeps DPAPI bound to the current user.
// Never prompt, and never fall back to saving a plaintext session.
func vaultData(data []byte, protect bool) ([]byte, error) {
	inLimit, outLimit := maxVaultBytes, maxSessionBytes
	if protect {
		inLimit, outLimit = maxSessionBytes, maxVaultBytes
	}
	if len(data) == 0 || len(data) > inLimit {
		return nil, errVaultData
	}

	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil || out.Data == nil {
		return nil, errVaultData
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	if out.Size == 0 || out.Size > uint32(outLimit) {
		return nil, errVaultData
	}
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return bytes.Clone(buf), nil
}

func (v *windowsVault) Load() ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f, err := os.Open(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errVaultData
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxVaultBytes+1))
	if err != nil {
		return nil, errVaultData
	}
	return vaultData(data, false)
}

func (v *windowsVault) Save(data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	sealed, err := vaultData(data, true)
	if err != nil {
		return errVaultSave
	}
	dir := filepath.Dir(v.path)
	if os.MkdirAll(dir, 0700) != nil {
		return errVaultSave
	}
	// A same-directory rename publishes a fully flushed DPAPI blob. A
	// failed write or replacement leaves the old login intact.
	f, err := os.CreateTemp(dir, ".session-*.tmp")
	if err != nil {
		return errVaultSave
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(sealed); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errVaultSave
	}
	from, err := windows.UTF16PtrFromString(f.Name())
	if err != nil {
		return errVaultSave
	}
	to, err := windows.UTF16PtrFromString(v.path)
	if err != nil || windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH) != nil {
		return errVaultSave
	}
	return nil
}

func (v *windowsVault) Clear() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	path, err := windows.UTF16PtrFromString(v.path)
	if err != nil {
		return errVaultClear
	}
	if err = windows.DeleteFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errVaultClear
	}
	return nil
}
