//go:build windows

package filepicker

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestDialogLayout(t *testing.T) {
	want := uintptr(88)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		want = 152
	}
	if got := unsafe.Sizeof(openFileName{}); got != want {
		t.Fatalf("OPENFILENAMEW size %d, want %d", got, want)
	}
	const slot = unsafe.Sizeof(uintptr(0))
	var d fileOpenDialog
	var item shellItem
	if unsafe.Offsetof(d.vtable.show) != 3*slot || unsafe.Offsetof(d.vtable.setOptions) != 9*slot ||
		unsafe.Offsetof(d.vtable.getOptions) != 10*slot || unsafe.Offsetof(d.vtable.setTitle) != 17*slot ||
		unsafe.Offsetof(d.vtable.getResult) != 20*slot || unsafe.Offsetof(item.vtable.getDisplayName) != 5*slot {
		t.Fatal("unexpected shell dialog vtable layout")
	}
}

func TestDownloadDirectory(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "原映 测试 & 1")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := directory(folder); err != nil || got != folder {
		t.Fatalf("directory returned %q, %v", got, err)
	}
	file := filepath.Join(folder, "example.exe")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", ".", "https://invalid.example", file, filepath.Join(root, "missing")} {
		if _, err := directory(bad); err == nil {
			t.Errorf("accepted %q as a directory", bad)
		}
	}
}

func TestRegularLocalVideo(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "原片.MKV")
	if regularLocalVideo(file) {
		t.Fatal("accepted missing file")
	}
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if regularLocalVideo(file) {
		t.Fatal("accepted empty file")
	}
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if !regularLocalVideo(file) {
		t.Fatal("rejected local file")
	}
	dir := filepath.Join(root, "directory.mp4")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if regularLocalVideo(dir) {
		t.Fatal("accepted directory")
	}
	if err := os.Symlink(root, filepath.Join(dir, "link")); err == nil {
		if regularLocalVideo(filepath.Join(dir, "link", "原片.MKV")) {
			t.Fatal("accepted symlinked parent directory")
		}
	}
}
