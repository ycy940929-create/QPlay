package quark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Entry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Duration int64  `json:"duration"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Dir      bool   `json:"dir"`
}

type grantInfo struct {
	share, pass, parent, grant string
	created                    time.Time
}

type item struct {
	FID      string `json:"fid"`
	Name     string `json:"file_name"`
	Token    string `json:"share_fid_token"`
	Size     int64  `json:"size"`
	Duration int64  `json:"duration"`
	Width    int    `json:"video_width"`
	Height   int    `json:"video_height"`
	Dir      bool   `json:"dir"`
}

type record struct {
	grantInfo
	item item
}

func (r record) entry() Entry {
	sum := sha256.Sum256([]byte(r.share + "\x00" + r.item.FID))
	i := r.item
	return Entry{ID: hex.EncodeToString(sum[:12]), Name: i.Name, Size: i.Size, Duration: i.Duration, Width: i.Width, Height: i.Height, Dir: i.Dir}
}

var (
	shareLink = regexp.MustCompile(`(?i)https?://(?:pan|drive)\.quark\.cn/s/([a-z0-9_-]{4,64})(?:\?([a-z0-9_+.=%&~-]*))?`)
	textPass  = regexp.MustCompile(`(?i)(?:提取码|提取碼|访问码|密码|口令|passcode|pwd)\s*[:：=]?\s*([0-9a-z]{4})\b`)
	validPass = regexp.MustCompile(`^[a-zA-Z0-9]{4}$`)
)

func parseShare(text, code string) (string, string, error) {
	m := shareLink.FindStringSubmatch(text)
	if len(m) < 2 {
		return "", "", errors.New("请粘贴有效的夸克网盘分享链接")
	}
	code = strings.TrimSpace(code)
	if code == "" && len(m) > 2 {
		q, _ := url.ParseQuery(m[2])
		for _, key := range []string{"pwd", "pwd_code", "passcode", "password", "code"} {
			if v := q.Get(key); v != "" {
				code = v
				break
			}
		}
	}
	if code == "" {
		if m := textPass.FindStringSubmatch(text); len(m) == 2 {
			code = m[1]
		}
	}
	if code != "" && !validPass.MatchString(code) {
		return "", "", ErrPasscode
	}
	return m[1], code, nil
}

func (c *Client) List(ctx context.Context, link, passcode, parent string) ([]Entry, error) {
	// Don't mix a guest listing with a concurrent startup login.
	c.mu.RLock()
	check := c.verification
	c.mu.RUnlock()
	if check != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-check.done:
		}
	}
	c.mu.RLock()
	s := c.active
	folder, found := c.entries[parent]
	c.mu.RUnlock()
	g := grantInfo{parent: "0"}
	if parent != "" && parent != "0" {
		if !found || !folder.item.Dir {
			return nil, errMissing
		}
		g = folder.grantInfo
		g.parent = folder.item.FID
		if strings.TrimSpace(link) != "" {
			id, _, err := parseShare(link, passcode)
			if err != nil || id != g.share {
				return nil, errors.New("文件夹与当前分享不匹配，请重新打开分享")
			}
		}
	} else {
		var err error
		g.share, g.pass, err = parseShare(link, passcode)
		if err != nil {
			return nil, err
		}
	}

	rows, err := s.list(ctx, g, "")
	c.afterRequest(s, err)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != s {
		return nil, errChanged
	}
	entries := make([]Entry, 0, len(rows))
	for _, row := range rows {
		e := row.entry()
		c.entries[e.ID] = row
		entries = append(entries, e)
	}
	return entries, nil
}

// When refreshing a file grant, there's no need to enumerate pages beyond
// the one containing that file.
func (s *session) list(ctx context.Context, g grantInfo, wanted string) ([]record, error) {
	res, err := s.request(ctx, drive+"share/sharepage/token", pc(), map[string]string{"pwd_id": g.share, "passcode": g.pass})
	if err != nil {
		return nil, err
	}
	if err = res.check(); err != nil {
		return nil, err
	}
	var t struct {
		Token string `json:"stoken"`
	}
	if json.Unmarshal(res.Data, &t) != nil || t.Token == "" {
		return nil, errFormat
	}
	g.grant = t.Token
	g.created = time.Now()
	q := pc()
	q.Set("pwd_id", g.share)
	q.Set("stoken", g.grant)
	q.Set("pdir_fid", g.parent)
	q.Set("_size", "100")
	q.Set("_fetch_share", "1")
	seen := make(map[string]bool)
	var rows []record
	for page := 1; page <= 100; page++ {
		q.Set("_page", strconv.Itoa(page))
		res, err = s.request(ctx, drive+"share/sharepage/detail", q, nil)
		if err != nil {
			return nil, err
		}
		if err = res.check(); err != nil {
			return nil, err
		}
		var batch struct {
			List []item `json:"list"`
		}
		if json.Unmarshal(res.Data, &batch) != nil {
			return nil, errFormat
		}
		prior := len(seen)
		for _, i := range batch.List {
			if i.FID == "" || i.Name == "" || seen[i.FID] {
				continue
			}
			seen[i.FID] = true
			if wanted != "" && i.FID != wanted {
				continue
			}
			rows = append(rows, record{g, i})
			if wanted != "" {
				return rows, nil
			}
		}
		if len(seen) == prior || (res.Metadata.Total > 0 && len(seen) >= res.Metadata.Total) || (res.Metadata.Total == 0 && len(batch.List) < 100) {
			return rows, nil
		}
	}
	return nil, errors.New("文件夹条目过多，请使用单独的子目录分享")
}

func (c *Client) Resolve(ctx context.Context, id string) (string, http.Header, error) {
	c.mu.RLock()
	r, found := c.entries[id]
	s := c.active
	logged := s.loggedIn
	c.mu.RUnlock()
	if !found || r.item.Dir {
		return "", nil, errMissing
	}
	if !logged {
		return "", nil, ErrLogin
	}
	if r.grant == "" || r.item.Token == "" || time.Since(r.created) > 50*time.Minute {
		rows, err := s.list(ctx, r.grantInfo, r.item.FID)
		c.afterRequest(s, err)
		if err != nil {
			return "", nil, err
		}
		if len(rows) != 1 || rows[0].item.Dir || rows[0].item.Size != r.item.Size {
			return "", nil, errMissing
		}
		r = rows[0]
		c.mu.Lock()
		if c.active != s {
			c.mu.Unlock()
			return "", nil, errChanged
		}
		c.entries[id] = r
		c.mu.Unlock()
	}
	raw, headers, err := s.media(ctx, r)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != s {
		return "", nil, errChanged
	}
	c.updateLocked(s, err)
	return raw, headers, err
}

func (s *session) media(ctx context.Context, r record) (string, http.Header, error) {
	if r.item.Token == "" {
		return "", nil, errors.New("分享未提供原文件读取权限")
	}
	q := pc()
	q.Set("sys", "win32")
	q.Set("ve", desktopAPI)
	q.Set("ut", "")
	q.Set("guid", "")
	res, err := s.request(ctx, drive+"file/download", q, map[string]any{
		"pwd_id": r.share, "stoken": r.grant,
		"fids": []string{r.item.FID}, "fids_token": []string{r.item.Token},
	})
	if err != nil {
		return "", nil, err
	}
	if err = res.check(); err != nil {
		return "", nil, err
	}
	var links []struct {
		URL string `json:"download_url"`
	}
	if json.Unmarshal(res.Data, &links) != nil || len(links) != 1 || links[0].URL == "" {
		return "", nil, errors.New("未获取到原文件地址，请确认账号有权下载该视频")
	}
	u, err := url.Parse(links[0].URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || !(strings.EqualFold(u.Hostname(), "drive.quark.cn") || strings.HasSuffix(strings.ToLower(u.Hostname()), ".drive.quark.cn")) {
		return "", nil, errors.New("夸克返回的媒体地址异常，已停止播放")
	}
	req := &http.Request{Header: headers()}
	for _, cookie := range s.http.Jar.Cookies(u) {
		req.AddCookie(cookie)
	}
	return links[0].URL, req.Header, nil
}
