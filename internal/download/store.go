// Package download keeps the original file on disk independently of playback.
package download

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"

	"local/qplay/internal/quark"
)

const Block = 128 << 10
const maxBlocks = 16 << 20

var (
	idPattern    = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
	noncePattern = regexp.MustCompile("^[a-f0-9]{24}$")
	errDisk      = errors.New("无法读写下载文件，请检查目录权限和剩余空间")
	errRecord    = errors.New("无法保存下载进度，请检查磁盘空间")
	errMismatch  = errors.New("下载文件已丢失或内容发生变化，请重新下载")
	crcTable     = crc32.MakeTable(crc32.Castagnoli)
)

// No URLs, cookies, passcodes or share grants in persistent state.
// Each 5-byte slot is a presence flag followed by its CRC32C.
type record struct {
	Entry                quark.Entry
	Folder, Nonce, Final string
	Marks                []byte
}

func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("<>:\"/\\|?*\u202e\u202d", r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if len(ext) > 16 || base == "" {
		return ""
	}
	length := 0
	for i, r := range base {
		length += utf16.RuneLen(r)
		if length > 136 {
			base = base[:i]
			break
		}
	}
	name = base + ext
	if !filepath.IsLocal(name) {
		name = "_" + name
	}
	return name
}

func valid(e quark.Entry) bool {
	return idPattern.MatchString(e.ID) && e.Size > 0 && e.Size <= maxBlocks*Block && !e.Dir && cleanName(e.Name) != ""
}
func count(size int64) int       { return int((size + Block - 1) / Block) }
func (t *Task) length(i int) int { return int(min(int64(Block), t.rec.Entry.Size-int64(i)*Block)) }
func (t *Task) part() string     { return filepath.Join(t.rec.Folder, ".qplay-"+t.rec.Nonce+".part") }
func (t *Task) path() string {
	if t.rec.Final != "" {
		return filepath.Join(t.rec.Folder, t.rec.Final)
	}
	return t.part()
}
func (t *Task) has(i int) bool { return t.rec.Final != "" || t.rec.Marks[5*i] == 1 }
func (t *Task) mark(i int, data []byte) {
	t.rec.Marks[i*5] = 1
	binary.LittleEndian.PutUint32(t.rec.Marks[i*5+1:], crc32.Checksum(data, crcTable))
	t.written += int64(len(data))
}

// Write the progress index only after the corresponding file data is durable.
func (t *Task) save() error {
	if t.file != nil && t.file.Sync() != nil {
		return errDisk
	}
	b, e := json.Marshal(t.rec)
	if e != nil {
		return errRecord
	}
	return AtomicWrite(t.index, b)
}

func AtomicWrite(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".qplay-*")
	if err != nil {
		return errRecord
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || os.Rename(f.Name(), name) != nil {
		return errRecord
	}
	return nil
}

func Create(dir, folder string, e quark.Entry) (*Task, error) {
	if !valid(e) || !filepath.IsAbs(folder) {
		return nil, errors.New("下载目录或文件信息不正确")
	}
	if os.MkdirAll(dir, 0700) != nil || os.MkdirAll(folder, 0700) != nil {
		return nil, errDisk
	}
	var id [12]byte
	rand.Read(id[:])
	t := newTask(dir, record{Entry: e, Folder: folder, Nonce: hex.EncodeToString(id[:]), Marks: make([]byte, 5*count(e.Size))})
	// Reserve this identity exclusively; never overwrite an existing transfer.
	reserve, err := os.OpenFile(t.index, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, errors.New("下载记录已存在或无法写入，请检查下载管理")
	}
	reserve.Close()
	f, err := os.OpenFile(t.part(), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		os.Remove(t.index)
		return nil, errDisk
	}
	sparse(f)
	f.Close()
	if err = t.save(); err != nil {
		os.Remove(t.part())
		os.Remove(t.index)
		return nil, err
	}
	return t, nil
}

func Load(dir string) []*Task {
	var list []*Task
	files, _ := os.ReadDir(dir)
	for _, fi := range files {
		if fi.IsDir() || !strings.HasSuffix(fi.Name(), ".json") {
			continue
		}
		var r record
		f, err := os.Open(filepath.Join(dir, fi.Name()))
		if err != nil {
			continue
		}
		err = json.NewDecoder(io.LimitReader(f, 128<<20)).Decode(&r)
		f.Close()
		if err != nil || !valid(r.Entry) || fi.Name() != r.Entry.ID+".json" || !noncePattern.MatchString(r.Nonce) || !filepath.IsAbs(r.Folder) {
			continue
		}
		if r.Final != "" && (filepath.Base(r.Final) != r.Final || !filepath.IsLocal(r.Final) || strings.ContainsAny(r.Final, "/\\:") || filepath.Ext(r.Final) != filepath.Ext(r.Entry.Name)) {
			continue
		}
		if r.Final == "" && len(r.Marks) != 5*count(r.Entry.Size) {
			continue
		}
		t := newTask(dir, r)
		if r.Final != "" {
			t.state = Complete
			t.written = r.Entry.Size
		} else {
			for i := 0; i < len(r.Marks)/5; i++ {
				if t.has(i) {
					t.written += int64(t.length(i))
				}
			}
			t.verify = true
		}
		list = append(list, t)
	}
	return list
}

// Recheck persisted ranges on restart. An unverified or damaged range is
// rescheduled; holes in a sparse file never count as downloaded data.
func (t *Task) check(ctx context.Context, repair bool) error {
	buf := make([]byte, Block)
	for i := 0; i < count(t.rec.Entry.Size); i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !t.has(i) {
			if repair {
				continue
			}
			return errMismatch
		}
		b := buf[:t.length(i)]
		_, e := t.file.ReadAt(b, int64(i)*Block)
		if e != nil && e != io.EOF {
			return errDisk
		}
		if e != nil || crc32.Checksum(b, crcTable) != binary.LittleEndian.Uint32(t.rec.Marks[5*i+1:]) {
			if !repair {
				return errMismatch
			}
			t.mu.Lock()
			t.rec.Marks[5*i] = 0
			t.written -= int64(len(b))
			t.mu.Unlock()
		}
	}
	return nil
}

// The published original is never overwritten, even if a file appears
// between assigning a filename and completing the last block.
func (t *Task) publish() error {
	info, err := t.file.Stat()
	if err != nil || info.Size() != t.rec.Entry.Size || t.written != t.rec.Entry.Size {
		return errMismatch
	}
	if err = t.save(); err != nil {
		return err
	}
	if t.file.Close() != nil {
		t.file = nil
		return errDisk
	}
	t.file = nil
	name := cleanName(t.rec.Entry.Name)
	ext := filepath.Ext(name)
	for i := 0; i < 10000; i++ {
		dest := name
		if i != 0 {
			dest = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext)
		}
		err = publishFile(t.part(), filepath.Join(t.rec.Folder, dest))
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return errDisk
		}
		t.rec.Final = dest
		t.rec.Marks = nil
		t.state = Complete
		return t.save()
	}
	return errDisk
}
