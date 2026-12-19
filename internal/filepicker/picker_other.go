//go:build !windows

package filepicker

import "errors"

// Choose is available in the Windows desktop application.
func Choose() (string, error) {
	return "", errors.New("仅 Windows 桌面版支持选择本地视频")
}

func Folder() (string, error) {
	return "", errors.New("仅 Windows 桌面版支持选择下载文件夹")
}

func OpenDir(path string) error {
	return errors.New("仅 Windows 桌面版支持打开下载文件夹")
}
