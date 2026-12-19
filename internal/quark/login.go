package quark

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

const qrGateway = "https://uop.quark.cn/cas/ajax/"

type login struct {
	session *session
	token   string
	expires time.Time
}

type qrData struct {
	Members struct {
		Token  string `json:"token"`
		Ticket string `json:"service_ticket"`
	} `json:"members"`
}

func qrParams() url.Values {
	var id [16]byte
	rand.Read(id[:])
	return url.Values{"client_id": {"532"}, "v": {"1.2"}, "request_id": {hex.EncodeToString(id[:])}}
}

// StartLogin uses a separate cookie jar until the phone has approved sign-in.
// The QR image is encoded locally without disclosing its payload to a QR service.
func (c *Client) StartLogin(ctx context.Context) (string, error) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.Lock()
	old := c.active
	c.pending = nil
	c.mu.Unlock()
	p := &login{session: newSession(c.transport)}
	res, err := p.session.request(ctx, qrGateway+"getTokenForQrcodeLogin", qrParams(), nil)
	if err != nil {
		return "", err
	}
	var qr qrData
	if res.httpStatus != 200 || res.Status != 2000000 || json.Unmarshal(res.Data, &qr) != nil || qr.Members.Token == "" {
		return "", errors.New("暂时无法获取登录二维码，请稍后刷新")
	}
	p.token = qr.Members.Token
	p.expires = time.Now().Add(2 * time.Minute)
	args := url.Values{
		"client_id": {"532"}, "ssb": {"weblogin"}, "token": {p.token}, "uc_param_str": {""},
		"uc_biz_str": {"S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0"},
	}
	img, err := qrcode.Encode("https://su.quark.cn/4_eMHBJ?"+args.Encode(), qrcode.Medium, 360)
	if err != nil {
		return "", errors.New("无法生成登录二维码")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != old {
		return "", errChanged
	}
	c.pending = p
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(img), nil
}

func (c *Client) PollLogin(ctx context.Context) (string, error) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.RLock()
	p, logged := c.pending, c.active.loggedIn
	c.mu.RUnlock()
	if p == nil {
		if logged {
			return "success", nil
		}
		return "expired", nil
	}
	if time.Now().After(p.expires) {
		c.clearLogin(p)
		return "expired", nil
	}
	params := qrParams()
	params.Set("token", p.token)
	res, err := p.session.request(ctx, qrGateway+"getServiceTicketByQrcodeToken", params, nil)
	if err != nil {
		return "", err
	}
	var qr qrData
	if len(res.Data) > 0 {
		_ = json.Unmarshal(res.Data, &qr)
	}
	msg := strings.ToLower(res.Message)
	switch {
	case res.Status == 2000000 && qr.Members.Ticket != "":
		if err = p.session.confirm(ctx, qr.Members.Ticket); err != nil {
			c.clearLogin(p)
			return "", err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.pending != p {
			return "expired", nil
		}
		c.acceptLocked(p.session)
		return "success", nil
	case strings.Contains(msg, "过期") || strings.Contains(msg, "失效") || strings.Contains(msg, "取消") || strings.Contains(msg, "expir") || strings.Contains(msg, "cancel"):
		c.clearLogin(p)
		return "expired", nil
	case strings.Contains(msg, "已扫") || strings.Contains(msg, "scanned") || strings.Contains(msg, "待确认"):
		return "scanned", nil
	case res.Status == 50004001 || res.Status == 2000000:
		return "waiting", nil
	default:
		// Some versions of the sign-in endpoint only identify an unconfirmed
		// challenge by the absence of a ticket. Bound its lifetime locally.
		if res.httpStatus == 200 && res.Status != 0 {
			return "waiting", nil
		}
		return "", errors.New("无法查询扫码状态，请刷新二维码")
	}
}

func (c *Client) clearLogin(p *login) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == p {
		c.pending = nil
	}
}

func (s *session) confirm(ctx context.Context, ticket string) error {
	if _, err := s.request(ctx, pan+"/account/info", url.Values{"st": {ticket}, "lw": {"scan"}}, nil); err != nil {
		return err
	}
	// Verify authentication against the same drive endpoint used for playback.
	// This also lets the drive rotate its session cookies.
	res, err := s.request(ctx, drive+"member", pc(), nil)
	if err != nil {
		return err
	}
	if res.check() != nil {
		return errors.New("夸克未确认登录，请重新扫码并在手机上确认")
	}
	return nil
}
