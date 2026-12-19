package filepicker

import (
	"runtime"
	"testing"
)

func TestVideoPaths(t *testing.T) {
	for _, path := range []string{
		`C:\电影\第 1 集.MKV`, `d:\QuarkLite\测试 🍿.Mp4`, `E:\clip.2026.webm`,
		`C:\my.avi`, `B:\COM10\A.m2ts`, `G:\.hidden\片段.H265`,
	} {
		if !validVideoPath(path) {
			t.Errorf("rejected %q", path)
		}
	}
}

func TestInvalidVideoPaths(t *testing.T) {
	for _, path := range []string{
		"", `..\clip.mp4`, `C:clip.mp4`, `C:/clip.mp4`, `?:\clip.mp4`, `\clip.mp4`,
		`\\server\share\clip.mp4`, `\\?\C:\clip.mp4`, `\\.\pipe\clip.mp4`, `\??\C:\clip.mp4`,
		`https://test.invalid/clip.mp4`, `file:///C:/clip.mp4`, `C:\video.txt:clip.mp4`,
		`C:\dir\..\clip.mp4`, `C:\dir\.\clip.mp4`, `C:\\clip.mp4`, `C:\dir.\clip.mp4`,
		`C:\clip.mp4.lnk`, `C:\clip.m3u8`, `C:\clip.mp4.part`, `C:\clip.mp4 `, `C:\.mp4`,
		`C:\NuL.mp4`, `C:\conIN$.mkv`, `C:\LPT2\clip.mp4`, `C:\COM¹.mp4`, `C:\AUX .mp4`,
		`C:\prn.2026.mp4`, `C:\folder?\clip.mp4`, "C:\\dir\x00file.mp4", "C:\\a\nb.mp4",
	} {
		if validVideoPath(path) {
			t.Errorf("accepted %q", path)
		}
	}
}

func TestUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS != "windows" {
		if path, err := Choose(); path != "" || err == nil {
			t.Fatal("expected an unsupported platform error")
		}
		if path, err := Folder(); path != "" || err == nil {
			t.Fatal("expected an unsupported folder picker error")
		}
		if OpenDir(t.TempDir()) == nil {
			t.Fatal("expected an unsupported directory opener error")
		}
	}
}
