package download

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"local/qplay/internal/quark"
	"local/qplay/internal/stream"
)

// Release individual CDN responses in any order while using the production
// scheduler, HTTP range reader, progress index and real temporary files.
type testCDN struct {
	t      *testing.T
	file   []byte
	mu     sync.Mutex
	calls  []int
	gates  []chan struct{}
	status int
}

func newTestCDN(t *testing.T, file []byte) *testCDN {
	n := count(int64(len(file)))
	c := &testCDN{t: t, file: file, calls: make([]int, n), gates: make([]chan struct{}, n), status: 206}
	for i := range c.gates {
		c.gates[i] = make(chan struct{})
	}
	return c
}

func (c *testCDN) release(ids ...int) {
	for _, i := range ids {
		close(c.gates[i])
	}
}

func (c *testCDN) finish() {
	for _, ch := range c.gates {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}

func (c *testCDN) RoundTrip(r *http.Request) (*http.Response, error) {
	var start, end int
	_, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
	if err != nil || start < 0 || start >= len(c.file) || start%Block != 0 || end != min(start+Block, len(c.file))-1 {
		c.t.Errorf("unexpected upstream range %q", r.Header.Get("Range"))
		return &http.Response{StatusCode: 416, Body: http.NoBody}, nil
	}
	i := start / Block
	c.mu.Lock()
	c.calls[i]++
	c.mu.Unlock()
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-c.gates[i]:
	}
	if c.status != 206 {
		return &http.Response{StatusCode: c.status, Body: io.NopCloser(strings.NewReader("secret"))}, nil
	}
	header := http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start, end, len(c.file))}}
	return &http.Response{StatusCode: 206, Header: header, ContentLength: int64(end - start + 1), Body: io.NopCloser(bytes.NewReader(c.file[start : end+1]))}, nil
}

func (c *testCDN) start(task *Task) {
	c.t.Helper()
	src := stream.NewWithTransport(int64(len(c.file)), func(context.Context) (string, http.Header, error) {
		return "https://test.drive.quark.cn/film?key=secret", http.Header{"Cookie": {"secret"}}, nil
	}, c)
	if err := task.Start(src); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testCDN) assertOnceExcept(skipped ...int) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	want := make([]int, len(c.calls))
	for i := range want {
		want[i] = 1
	}
	for _, i := range skipped {
		want[i] = 0
	}
	for i, n := range c.calls {
		if n != want[i] {
			c.t.Fatalf("range %d: got calls %v, want %v", i, c.calls, want)
		}
	}
}

func taskFixture(t *testing.T) (*Task, []byte) {
	t.Helper()
	dir := t.TempDir()
	file := make([]byte, 12*Block+37)
	for i := range file {
		file[i] = byte((i + 27*(i/Block)) % 251)
	}
	task, err := Create(filepath.Join(dir, "index"), filepath.Join(dir, "video"), quark.Entry{ID: "movie1", Name: "电影.mkv", Size: int64(len(file))})
	if err != nil {
		t.Fatal(err)
	}
	return task, file
}

func getRange(ctx context.Context, task *Task, span string) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(ctx, "GET", "/video", nil)
		req.Header.Set("Range", span)
		w := httptest.NewRecorder()
		task.ServeHTTP(w, req)
		done <- w
	}()
	return done
}

func assertComplete(t *testing.T, task *Task, file []byte) string {
	t.Helper()
	<-task.stopped
	if info := task.Info(); info.State != Complete || info.Done != int64(len(file)) || info.Active != 0 || info.Error != "" {
		t.Fatalf("not complete: %+v", info)
	}
	path, err := task.LocalPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, file) {
		t.Fatalf("published data mismatch, bytes=%d err=%v", len(data), err)
	}
	if _, err := os.Stat(task.part()); !os.IsNotExist(err) {
		t.Fatalf("partial file still present: %v", err)
	}
	return path
}

func TestSeekPrioritizesMissingBlockOverSequentialQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		c := newTestCDN(t, file)
		c.start(task)
		defer task.Pause()
		synctest.Wait()
		if task.Info().Active != 4 || c.calls[0] != 1 || c.calls[12] != 1 {
			t.Fatalf("missing initial header/index probes: %v", c.calls)
		}
		const offset = 7*Block + 15
		result := getRange(t.Context(), task, fmt.Sprintf("bytes=%d-%d", offset, offset+76))
		synctest.Wait()
		// Completing only the index makes the sparse file appear full.
		// The next slot must nevertheless fetch the seek target.
		c.release(12)
		synctest.Wait()
		st, err := os.Stat(task.part())
		if err != nil || st.Size() != int64(len(file)) || task.Info().Done != 37 || c.calls[7] != 1 || c.calls[3] != 0 {
			t.Fatalf("seek order=%v info=%+v err=%v", c.calls, task.Info(), err)
		}
		select {
		case <-result:
			t.Fatal("served a sparse hole")
		default:
		}
		c.release(7)
		w := <-result
		if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), file[offset:offset+77]) || task.Stats().Delivered != 77 {
			t.Fatalf("bad seek response %d, length=%d", w.Code, w.Body.Len())
		}
		synctest.Wait()
		if c.calls[8] != 1 || c.calls[3] != 0 {
			t.Fatalf("did not read forward after seek: %v", c.calls)
		}
		c.finish()
		assertComplete(t, task, file)
		c.assertOnceExcept()
		w = <-getRange(t.Context(), task, fmt.Sprintf("bytes=%d-%d", Block-12, Block+9))
		if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), file[Block-12:Block+10]) {
			t.Error("cross-block read failed")
		}
		w = <-getRange(t.Context(), task, "bytes=0-7,12-13")
		if w.Code != 416 {
			t.Fatalf("multi-range code %d", w.Code)
		}
	})
}

func TestPauseAndResumeRetainsWrittenBlocksAndWaitingReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		c := newTestCDN(t, file)
		c.start(task)
		defer task.Pause()
		c.release(0, 1, 12)
		synctest.Wait()
		result := getRange(t.Context(), task, fmt.Sprintf("bytes=%d-%d", 9*Block, 9*Block+15))
		synctest.Wait()
		task.Pause()
		if info := task.Info(); info.State != Paused || info.Done != 2*Block+37 || info.Active != 0 {
			t.Fatalf("pause: %+v", info)
		}
		if _, err := task.LocalPath(); err == nil {
			t.Fatal("incomplete file reported as playable local file")
		}
		select {
		case <-result:
			t.Fatal("missing block returned while paused")
		default:
		}
		resumed := newTestCDN(t, file)
		resumed.start(task)
		synctest.Wait()
		if resumed.calls[9] != 1 {
			t.Fatal("lost waiting reader")
		}
		resumed.release(9)
		w := <-result
		if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), file[9*Block:9*Block+16]) {
			t.Fatal("wrong bytes after resuming")
		}
		resumed.finish()
		assertComplete(t, task, file)
		resumed.assertOnceExcept(0, 1, 12)
	})
}

func TestRestartVerifiesDamagedAndTruncatedBlocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		c := newTestCDN(t, file)
		c.start(task)
		defer task.Pause()
		c.release(0, 1, 12)
		synctest.Wait()
		task.Pause()
		f, err := os.OpenFile(task.part(), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteAt([]byte{file[11] ^ 0xff}, 11); err != nil {
			t.Fatal(err)
		}
		if err = f.Truncate(int64(len(file) - 1)); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(task.index)
		if err != nil || bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("quark.cn")) {
			t.Fatal("unsafe or missing progress index")
		}
		loaded := Load(filepath.Dir(task.index))
		if len(loaded) != 1 || loaded[0].Info().State != Paused {
			t.Fatal("incomplete task not restored")
		}
		restored := loaded[0]
		fresh := newTestCDN(t, file)
		fresh.start(restored)
		defer restored.Pause()
		synctest.Wait()
		if restored.Info().Done != Block {
			t.Fatalf("only block 1 should survive verification: %+v", restored.Info())
		}
		result := getRange(t.Context(), restored, "bytes=0-19")
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("read corrupted bytes")
		default:
		}
		fresh.finish()
		w := <-result
		if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), file[:20]) {
			t.Fatalf("did not serve repaired interval: %d", w.Code)
		}
		assertComplete(t, restored, file)
		fresh.assertOnceExcept(1)
	})
}

func TestPublishDoesNotReplaceSameNameOrRemoveOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		dir := filepath.Dir(task.index)
		folder := task.Info().Folder
		if _, err := Create(dir, folder, task.Entry()); err == nil {
			t.Fatal("duplicate task replaced its progress index")
		}
		c := newTestCDN(t, file)
		c.start(task)
		defer task.Pause()
		synctest.Wait()
		// Another program creates files with these names after our task starts.
		existing := []string{"电影.mkv", "电影 (1).mkv"}
		for _, name := range existing {
			if err := os.WriteFile(filepath.Join(folder, name), []byte("keep me"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		c.finish()
		path := assertComplete(t, task, file)
		if filepath.Base(path) != "电影 (2).mkv" {
			t.Fatalf("unexpected name %q", path)
		}
		restored := Load(dir)
		if len(restored) != 1 || restored[0].Info().State != Complete {
			t.Fatal("completed record was lost")
		}
		if got, err := restored[0].LocalPath(); err != nil || got != path {
			t.Fatalf("restored path %s err=%v", got, err)
		}
		if err := restored[0].Remove(); err != nil {
			t.Fatal(err)
		}
		if len(Load(dir)) != 0 {
			t.Fatal("stale progress index")
		}
		for _, name := range existing {
			if b, err := os.ReadFile(filepath.Join(folder, name)); err != nil || string(b) != "keep me" {
				t.Fatalf("overwrote %q", name)
			}
		}
		if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, file) {
			t.Fatal("removing a completed record removed the video")
		}
	})
}

func TestHTTP429StopsDownloadAndDoesNotPublish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		c := newTestCDN(t, file)
		c.status = 429
		c.start(task)
		defer task.Pause()
		synctest.Wait()
		c.release(0)
		<-task.stopped
		if info := task.Info(); info.State != Failed || info.Active != 0 || info.Done != 0 || info.Error == "" || strings.Contains(info.Error, "secret") {
			t.Fatalf("failure status %+v", info)
		}
		requests := 0
		for _, n := range c.calls {
			requests += n
		}
		if requests != 4 || c.calls[0] != 1 {
			t.Fatalf("requests continued after denial: %v", c.calls)
		}
		if _, err := os.Stat(filepath.Join(task.Info().Folder, task.Entry().Name)); !os.IsNotExist(err) {
			t.Fatal("published a partial download")
		}
		if err := task.Remove(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{task.part(), task.index} {
			if _, err := os.Stat(name); !os.IsNotExist(err) {
				t.Fatalf("temporary file retained: %s", name)
			}
		}
	})
}

func TestFinalCheckRejectsDamageDuringDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		c := newTestCDN(t, file)
		c.start(task)
		defer task.Pause()
		c.release(0)
		synctest.Wait()
		if task.Info().Done != Block {
			t.Fatal("first block not written")
		}
		if _, err := task.file.WriteAt([]byte{file[9] ^ 0xff}, 9); err != nil {
			t.Fatal(err)
		}
		c.finish()
		<-task.stopped
		if info := task.Info(); info.State != Failed || info.Error != errMismatch.Error() {
			t.Fatalf("failed to detect damage: %+v", info)
		}
		if _, err := task.LocalPath(); err == nil {
			t.Fatal("published a corrupt file")
		}
	})
}

func TestCanceledReadDropsUrgencyWithoutCancelingDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, file := taskFixture(t)
		c := newTestCDN(t, file)
		c.start(task)
		defer task.Pause()
		ctx, cancel := context.WithCancel(t.Context())
		r := &reader{task: task, ctx: ctx, last: -1}
		result := make(chan error, 1)
		go func() { _, err := r.ReadAt(make([]byte, 64), 8*Block); result <- err }()
		synctest.Wait()
		cancel()
		if err := <-result; err != context.Canceled {
			t.Fatalf("waiting reader: %v", err)
		}
		synctest.Wait()
		if len(task.urgent) != 0 || task.Info().State != Running {
			t.Fatalf("reader left stale priority or interrupted download: %+v", task.Info())
		}
		c.finish()
		assertComplete(t, task, file)
		c.assertOnceExcept()
	})
}
