package httpapi

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/miaonex/noderivo/server/internal/store"
)

type platformMailStore interface {
	PlatformMail(context.Context) (store.PlatformMail, error)
	SavePlatformMail(context.Context, store.PlatformMail, string, string) error
}

func (a *API) mailCipher() (cipher.AEAD, error) {
	block, err := aes.NewCipher(a.mailKey)
	if err != nil {
		return nil, errors.New("邮件配置主密钥不可用")
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func routeAddr(r *store.MailRoute) string    { return net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) }
func routeBinding(r *store.MailRoute) []byte { return []byte(routeAddr(r) + "\x00" + r.User) }

func (a *API) openMail(r *store.MailRoute) (*accountMail, error) {
	m := &accountMail{implicitTLS: r.ImplicitTLS, addr: routeAddr(r), host: r.Host, from: r.From, user: r.User}
	if r.Secret != "" {
		c, err := a.mailCipher()
		if err != nil {
			return nil, err
		}
		sealed, err := base64.StdEncoding.DecodeString(r.Secret)
		if err != nil || len(sealed) < c.Overhead() {
			return nil, errors.New("邮件凭据格式无效")
		}
		plain, err := c.Open(nil, nil, sealed, routeBinding(r))
		if err != nil {
			return nil, errors.New("邮件凭据解密失败")
		}
		m.password = string(plain)
	}
	return m, nil
}
func (a *API) effectiveMail(ctx context.Context) (*accountMail, bool, error) {
	st, ok := a.store.(platformMailStore)
	if !ok {
		return a.publicMail, a.allowSignup, nil
	}
	state, err := st.PlatformMail(ctx)
	if err != nil {
		return nil, false, err
	}
	signup := a.allowSignup
	if state.Signup != nil {
		signup = *state.Signup
	}
	if state.Active == nil {
		return a.publicMail, signup && a.publicMail != nil, nil
	}
	mail, err := a.openMail(state.Active)
	return mail, signup, err
}

func (a *API) environmentRoute() *store.MailRoute {
	m := a.publicMail
	if m == nil {
		return nil
	}
	_, port, _ := net.SplitHostPort(m.addr)
	n, _ := strconv.Atoi(port)
	return &store.MailRoute{ImplicitTLS: m.implicitTLS, Host: m.host, Port: n, From: m.from, User: m.user}
}
func publicRoute(r *store.MailRoute, hasPassword bool) any {
	if r == nil {
		return nil
	}
	return map[string]any{"implicit_tls": r.ImplicitTLS, "host": r.Host, "port": r.Port, "from": r.From, "user": r.User, "has_password": hasPassword}
}
func (a *API) mailView(s store.PlatformMail) any {
	active := s.Active
	source := "后台"
	hasPassword := false
	if active != nil {
		hasPassword = active.Secret != ""
	} else if active = a.environmentRoute(); active != nil {
		source = "部署环境"
		hasPassword = a.publicMail.password != ""
	} else {
		source = "未配置"
	}
	enabled := a.allowSignup
	if s.Signup != nil {
		enabled = *s.Signup
	}
	return map[string]any{"revision": s.Revision, "source": source, "active": publicRoute(active, hasPassword), "draft": publicRoute(s.Draft, s.Draft != nil && s.Draft.Secret != ""), "signup": enabled, "test_result": s.TestResult, "tested_at": s.TestedAt, "key_ready": len(a.mailKey) == 32}
}

type mailInput struct {
	ImplicitTLS                           bool `json:"implicit_tls"`
	Revision                              int64
	Host, From, User, Password, Recipient string
	Port                                  int
	Enabled                               *bool
}

func (a *API) makeDraft(s store.PlatformMail, in mailInput) (*store.MailRoute, error) {
	r := &store.MailRoute{ImplicitTLS: in.ImplicitTLS, Host: strings.ToLower(strings.TrimSpace(in.Host)), Port: in.Port, From: strings.TrimSpace(in.From), User: strings.TrimSpace(in.User)}
	if r.Port < 1 || r.Port > 65535 || r.Host == "" || len(r.Host) > 253 || strings.ContainsAny(r.Host, " /@?#\\\r\n\t") || (strings.Contains(r.Host, ":") && net.ParseIP(r.Host) == nil) || r.From == "" || !validAccountEmail(r.From) || strings.ContainsAny(r.User, "\x00\r\n") {
		return nil, errors.New("请检查 SMTP 主机、端口、发件地址和用户名")
	}
	c, err := a.mailCipher()
	if err != nil {
		return nil, err
	}
	old := s.Draft
	if old == nil {
		old = s.Active
	}
	password := in.Password
	if password == "" && r.User != "" {
		if old != nil && old.Host == r.Host && old.Port == r.Port && old.User == r.User {
			r.Secret = old.Secret
		}
		if old == nil && a.publicMail != nil && a.publicMail.addr == routeAddr(r) && a.publicMail.user == r.User {
			password = a.publicMail.password
		}
	}
	if password != "" {
		r.Secret = base64.StdEncoding.EncodeToString(c.Seal(nil, nil, []byte(password), routeBinding(r)))
	}
	if (r.User == "") != (r.Secret == "") {
		return nil, errors.New("设置或更换 SMTP 主机、端口、账号时，请同时填写对应密码")
	}
	return r, nil
}

func (a *API) platformMail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	st, ok := a.store.(platformMailStore)
	if !ok {
		writeError(w, 503, "unavailable", "邮件配置存储不可用")
		return
	}
	s, err := st.PlatformMail(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if r.Method == "GET" {
		writeJSON(w, 200, a.mailView(s))
		return
	}
	var in mailInput
	if decodeJSONLimit(w, r, &in, 8192) != nil {
		return
	}
	conflict := func() { writeError(w, 409, "conflict", "邮件设置已更新，请重新载入后再操作") }
	if in.Revision != s.Revision {
		conflict()
		return
	}
	action := r.PathValue("action")
	switch action {
	case "draft":
		draft, err := a.makeDraft(s, in)
		if err != nil {
			writeError(w, 400, "invalid_mail", err.Error())
			return
		}
		s.Draft = draft
		s.TestResult = ""
		s.TestedAt = nil
	case "test":
		if s.Draft == nil || in.Recipient == "" || !validAccountEmail(in.Recipient) {
			writeError(w, 400, "invalid_test", "请保存草稿并输入有效的收件地址")
			return
		}
		m, err := a.openMail(s.Draft)
		if err != nil {
			writeError(w, 503, "mail_secret", err.Error())
			return
		}
		err = m.send(r.Context(), in.Recipient, "test", "")
		now := time.Now().UTC()
		s.TestedAt = &now
		s.TestResult = "accepted"
		if err != nil {
			s.TestResult = err.Error()
		}
	case "activate":
		if s.Draft == nil || s.TestResult != "accepted" || a.consoleOrigin == "" {
			writeError(w, 400, "untested", "请配置 Console HTTPS 地址，并先完成草稿试发")
			return
		}
		if _, err := a.openMail(s.Draft); err != nil {
			writeError(w, 503, "mail_secret", err.Error())
			return
		}
		s.Active = s.Draft
		s.Draft = nil
	case "signup":
		if in.Enabled == nil || (*in.Enabled && (a.consoleOrigin == "" || (s.Active == nil && a.publicMail == nil))) {
			writeError(w, 400, "mail_required", "请先启用邮件服务")
			return
		}
		s.Signup = in.Enabled
	default:
		writeError(w, 404, "not_found", "未知操作")
		return
	}
	err = st.SavePlatformMail(r.Context(), s, currentUser(r).ID, action)
	if errors.Is(err, store.ErrMailConflict) {
		conflict()
		return
	}
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	s.Revision++
	writeJSON(w, 200, a.mailView(s))
}
