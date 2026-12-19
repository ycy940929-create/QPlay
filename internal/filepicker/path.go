// Package filepicker provides native dialogs for local videos and download folders.
package filepicker

import (
	"strings"
	"unicode/utf8"
)

var extensions = []string{
	"mkv", "mp4", "m4v", "mov", "avi", "mpg", "mpeg", "ts", "m2ts", "mts",
	"webm", "flv", "wmv", "rmvb", "3gp", "vob", "ogv", "mxf", "hevc", "h265", "h264",
}

// Check the spelling before querying the filesystem. Never turn relative paths,
// URL schemes, alternate data streams or Windows device names into filenames.
func validVideoPath(path string) bool {
	if len(path) < 4 || path[1:3] != ":\\" || !utf8.ValidString(path) {
		return false
	}
	if c := path[0]; !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
		return false
	}
	parts := strings.Split(path[3:], "\\")
	for _, name := range parts {
		if name == "" || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") ||
			strings.ContainsAny(name, "/:\"*?<>|") || strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 {
			return false
		}
		stem, _, _ := strings.Cut(name, ".")
		stem = strings.ToUpper(strings.TrimRight(stem, " "))
		switch stem {
		case "CON", "CONIN$", "CONOUT$", "AUX", "PRN", "NUL", "CLOCK$":
			return false
		}
		if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
			if n, length := utf8.DecodeRuneInString(stem[3:]); len(stem) == 3+length && strings.ContainsRune("0123456789¹²³", n) {
				return false
			}
		}
	}
	file := parts[len(parts)-1]
	dot := strings.LastIndexByte(file, '.')
	if dot <= 0 {
		return false
	}
	for _, ext := range extensions {
		if strings.EqualFold(file[dot+1:], ext) {
			return true
		}
	}
	return false
}
