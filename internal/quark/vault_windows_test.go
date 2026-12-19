package quark

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSessionVaultRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "用户设置")
	v := newSessionVault(dir)
	if got, err := v.Load(); err != nil || got != nil {
		t.Fatalf("missing session: %v", err)
	}
	if err := v.Clear(); err != nil {
		t.Fatalf("clear before first save: %v", err)
	}
	for _, data := range [][]byte{
		[]byte("synthetic-session-0123456789"),
		[]byte("new-session\x00synthetic-登录凭据"),
	} {
		if err := v.Save(data); err != nil {
			t.Fatal(err)
		}
		sealed, err := os.ReadFile(filepath.Join(dir, "session.dat"))
		if err != nil || len(sealed) == 0 || bytes.Contains(sealed, data) {
			t.Fatal("missing or unprotected session file")
		}
		// Simulate restarting the application as the same Windows user.
		got, err := newSessionVault(dir).Load()
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("session did not round-trip: %v", err)
		}
	}
	for range 2 {
		if err := v.Clear(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := v.Load(); err != nil || got != nil {
		t.Fatalf("after logout: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("session or staging file remained after logout")
	}
}

func TestSessionVaultRejectsInvalidData(t *testing.T) {
	dir := t.TempDir()
	v := newSessionVault(dir)
	boundary := bytes.Repeat([]byte{0x6e}, maxSessionBytes)
	if err := v.Save(boundary); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{nil, make([]byte, maxSessionBytes+1)} {
		if err := v.Save(invalid); err == nil {
			t.Fatal("invalid session accepted")
		}
	}
	if got, err := v.Load(); err != nil || !bytes.Equal(got, boundary) {
		t.Fatal("failed save changed the previous session")
	}
	path := filepath.Join(dir, "session.dat")
	for _, invalid := range [][]byte{nil, []byte("not a DPAPI blob"), make([]byte, maxVaultBytes+1)} {
		if err := os.WriteFile(path, invalid, 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := v.Load(); err == nil || got != nil {
			t.Fatal("invalid disk data accepted")
		}
	}
	if err := v.Clear(); err != nil {
		t.Fatal(err)
	}
}

func TestSessionVaultFailedReplacementPreservesPriorSession(t *testing.T) {
	dir := t.TempDir()
	v := newSessionVault(dir)
	old := []byte("previous-test-session")
	if err := v.Save(old); err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, "session.dat"))
	if err != nil {
		t.Fatal(err)
	}
	// Deny delete sharing to force a failure at the final atomic rename.
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	saveErr := v.Save([]byte("replacement-test-session"))
	if err = windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	if saveErr == nil {
		t.Fatal("replaced a locked file")
	}
	if got, err := v.Load(); err != nil || !bytes.Equal(got, old) {
		t.Fatal("lost previous session after failed rename")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "session.dat" {
		t.Fatal("staging file remained after failure")
	}
}
