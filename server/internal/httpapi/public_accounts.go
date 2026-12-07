package httpapi

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/miaonex/noderivo/server/internal/id"
	"github.com/miaonex/noderivo/server/internal/store"
	"golang.org/x/crypto/bcrypt"
)

type accountStore interface {
	IssueAccountLink(context.Context, string, string, string, string, string) error
	AccountLinkValid(context.Context, string, string) (bool, error)
	CompleteAccountLink(context.Context, string, string, string, string) (string, error)
}
type accountMail struct {
	addr, host, from, user, password string
	implicitTLS                      bool
}

func (a *API) ConfigurePublicAccounts(env func(string) string) error {
	if raw := env("NODERIVO_MAIL_MASTER_KEY"); raw != "" {
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(key) != 32 {
			return errors.New("NODERIVO_MAIL_MASTER_KEY must encode 32 bytes in base64")
		}
		a.mailKey = key
	}
	if raw := env("NODERIVO_REQUIRE_ADMIN_RECOVERY_EMAIL"); raw != "" {
		required, err := strconv.ParseBool(raw)
		if err != nil {
			return errors.New("invalid NODERIVO_REQUIRE_ADMIN_RECOVERY_EMAIL")
		}
		a.requireAdminEmail = required
	}
	raw := env("NODERIVO_PUBLIC_SIGNUP")
	if raw != "" {
		enabled, err := strconv.ParseBool(raw)
		if err != nil {
			return errors.New("invalid NODERIVO_PUBLIC_SIGNUP")
		}
		a.allowSignup = enabled
	}
	addr := env("NODERIVO_SMTP_ADDR")
	if addr == "" && !a.allowSignup {
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	from := env("NODERIVO_MAIL_FROM")
	if err != nil || host == "" || from == "" || !validAccountEmail(from) || a.consoleOrigin == "" {
		return errors.New("mail requires SMTP host:port, sender and Console origin")
	}
	m := &accountMail{addr: addr, host: host, from: from, user: env("NODERIVO_SMTP_USER"), password: env("NODERIVO_SMTP_PASSWORD")}
	if raw := env("NODERIVO_SMTP_IMPLICIT_TLS"); raw != "" {
		m.implicitTLS, err = strconv.ParseBool(raw)
		if err != nil {
			return errors.New("invalid NODERIVO_SMTP_IMPLICIT_TLS")
		}
	}
	if (m.user == "") != (m.password == "") {
		return errors.New("incomplete SMTP credentials")
	}
	a.publicMail = m
	return nil
}

// Some SMTP relays advertise LOGIN as their only password mechanism.
type smtpLogin struct {
	user, password string
	step           int
}

func (a *smtpLogin) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("SMTP LOGIN requires TLS")
	}
	return "LOGIN", nil, nil
}
func (a *smtpLogin) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	switch a.step {
	case 1:
		return []byte(a.user), nil
	case 2:
		return []byte(a.password), nil
	}
	return nil, errors.New("unexpected SMTP LOGIN challenge")
}

func (m *accountMail) send(ctx context.Context, to, purpose, link string) (failure error) {
	stage := "连接 SMTP"
	defer func() {
		if failure != nil {
			failure = errors.New(stage + "失败")
		}
	}()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	tlsConfig := &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
	if m.implicitTLS {
		stage = "建立 SMTP TLS 连接"
		secure := tls.Client(conn, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return err
		}
		conn = secure
	}
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	defer c.Close()
	if !m.implicitTLS {
		stage = "协商 STARTTLS"
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err = c.StartTLS(tlsConfig); err != nil {
				return err
			}
		} else if !net.ParseIP(m.host).IsLoopback() || m.user != "" {
			return errors.New("SMTP STARTTLS required")
		}
	}
	stage = "SMTP 认证"
	if m.user != "" {
		_, advertised := c.Extension("AUTH")
		methods := strings.Fields(strings.ToUpper(advertised))
		var auth smtp.Auth
		switch {
		case slices.Contains(methods, "PLAIN"):
			auth = smtp.PlainAuth("", m.user, m.password, m.host)
		case slices.Contains(methods, "LOGIN"):
			auth = &smtpLogin{user: m.user, password: m.password}
		default:
			return errors.New("unsupported SMTP authentication mechanism")
		}
		if err = c.Auth(auth); err != nil {
			return err
		}
	}
	stage = "提交发件人或收件人"
	if err = c.Mail(m.from); err != nil {
		return err
	}
	if err = c.Rcpt(to); err != nil {
		return err
	}
	stage = "提交邮件内容"
	out, err := c.Data()
	if err != nil {
		return err
	}
	subject, action := "Verify your NodeRivo email", "完成注册"
	if purpose == "reset" {
		subject, action = "Reset your NodeRivo password", "重置密码"
	}
	body := fmt.Sprintf("使用以下链接%s，有效期 20 分钟。如果不是你发起的请求，请忽略此邮件。\r\n%s", action, link)
	if purpose == "bind" {
		subject = "Verify your NodeRivo recovery email"
		body = fmt.Sprintf("请在你已登录的 NodeRivo「账户与安全」中输入此验证码（20 分钟内有效）。如果不是你发起的请求，请忽略此邮件。\r\n%s", link)
	}
	if purpose == "test" {
		subject = "NodeRivo SMTP test"
		body = "这是一封平台邮件服务测试邮件。收到后，可以回到平台管理启用这份配置。"
	}
	_, err = fmt.Fprintf(out, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s\r\n", m.from, to, subject, body)
	if err != nil {
		return err
	}
	return out.Close()
}

func (a *API) accountAction(w http.ResponseWriter, r *http.Request) (accountStore, string, *accountMail, bool) {
	purpose := r.PathValue("purpose")
	st, ok := a.store.(accountStore)
	mail, signup, err := a.effectiveMail(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return nil, "", nil, false
	}
	if !ok || mail == nil || (purpose != "signup" && purpose != "reset") || (purpose == "signup" && !signup) {
		writeError(w, 404, "unavailable", "此操作未开放")
		return nil, "", nil, false
	}
	return st, purpose, mail, true
}

func (a *API) requestAccountMail(w http.ResponseWriter, r *http.Request) {
	st, purpose, mail, ok := a.accountAction(w, r)
	if !ok {
		return
	}
	var in struct{ Email string }
	if decodeJSON(w, r, &in) != nil {
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email == "" || !validAccountEmail(email) {
		writeError(w, 400, "invalid_email", "请输入有效邮箱")
		return
	}
	token, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	err = st.IssueAccountLink(r.Context(), purpose, email, digest(token), digest(a.clientIPs.Resolve(r)), digest(email))
	if errors.Is(err, store.ErrMailLimit) {
		writeError(w, 429, "mail_limit", "请求过于频繁，请稍后再试")
		return
	}
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if err = mail.send(r.Context(), email, purpose, a.consoleOrigin+"/#/account/"+purpose+"/"+token); err != nil {
		a.logger.Warn("account mail delivery failed", "purpose", purpose)
		writeError(w, 503, "mail_unavailable", "邮件发送失败，请稍后重试")
		return
	}
	a.logger.Info("account mail accepted", "purpose", purpose)
	w.WriteHeader(204)
}

func (a *API) completeAccountMail(w http.ResponseWriter, r *http.Request) {
	st, purpose, _, ok := a.accountAction(w, r)
	if !ok {
		return
	}
	var in struct{ Token, Username, Password string }
	if decodeJSON(w, r, &in) != nil {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if !validAccountPassword(in.Password) || (purpose == "signup" && !validUsername(in.Username)) {
		writeError(w, 400, "invalid_account", "请检查用户名和密码（8 至 72 字节）")
		return
	}
	invalid := func() { writeError(w, 400, "invalid_link", "链接无效或已过期，请重新申请") }
	if len(in.Token) != 43 {
		invalid()
		return
	}
	hash := digest(in.Token)
	valid, err := st.AccountLinkValid(r.Context(), purpose, hash)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if !valid {
		invalid()
		return
	}
	pwd, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	user, err := st.CompleteAccountLink(r.Context(), purpose, hash, in.Username, string(pwd))
	var dbErr *pgconn.PgError
	if errors.Is(err, store.ErrNotFound) {
		invalid()
		return
	}
	if errors.As(err, &dbErr) && dbErr.Code == "23505" {
		writeError(w, 409, "account_exists", "用户名或邮箱已被使用，请登录或更换用户名")
		return
	}
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if purpose == "reset" {
		a.tunnels.CloseUser(user, "password_changed")
		a.access.revokeUser(user)
	}
	a.logger.Info("account mail action completed", "purpose", purpose)
	w.WriteHeader(204)
}
