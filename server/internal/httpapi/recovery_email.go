package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/miaonex/noderivo/server/internal/id"
	"github.com/miaonex/noderivo/server/internal/store"
)

type recoveryEmailStore interface {
	RecoveryEmail(context.Context, string) (string, error)
	IssueRecoveryBinding(context.Context, string, string, string, string, string, string) error
	ConfirmRecoveryBinding(context.Context, string, string) error
}

func (a *API) recoveryStore(w http.ResponseWriter) (recoveryEmailStore, bool) {
	st, ok := a.store.(recoveryEmailStore)
	if !ok {
		writeError(w, 503, "unavailable", "恢复邮箱暂不可用")
	}
	return st, ok
}

func (a *API) getRecoveryEmail(w http.ResponseWriter, r *http.Request) {
	st, ok := a.recoveryStore(w)
	if !ok {
		return
	}
	u := currentUser(r)
	email, err := st.RecoveryEmail(r.Context(), u.ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"verified_email": email, "required": a.requireAdminEmail && u.Role == "admin"})
}

func (a *API) requestRecoveryEmail(w http.ResponseWriter, r *http.Request) {
	st, ok := a.recoveryStore(w)
	if !ok {
		return
	}
	var in struct{ Email, Password string }
	if decodeJSON(w, r, &in) != nil {
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email == "" || !validAccountEmail(email) {
		writeError(w, 400, "invalid_email", "请输入有效邮箱")
		return
	}
	mail, _, err := a.effectiveMail(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if mail == nil {
		writeError(w, 503, "mail_unavailable", "请先启用平台邮件服务")
		return
	}
	user := currentUser(r).ID
	key := "recovery-email:" + user
	if !a.limiter.allow(key, time.Now()) {
		writeError(w, 429, "limit", "尝试过于频繁，请稍后重试")
		return
	}
	token, err := id.Token(16)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	err = st.IssueRecoveryBinding(r.Context(), user, email, in.Password, digest(token), digest(a.clientIPs.Resolve(r)), digest(email))
	switch {
	case errors.Is(err, store.ErrInvalidCredentials):
		a.limiter.fail(key, time.Now())
		writeError(w, 400, "invalid_password", "当前密码错误")
		return
	case errors.Is(err, store.ErrMailLimit):
		writeError(w, 429, "mail_limit", "发送过于频繁，请稍后重试")
		return
	case err != nil:
		a.internalError(w, r, err)
		return
	}
	if err = mail.send(r.Context(), email, "bind", token); err != nil {
		writeError(w, 503, "mail_unavailable", "邮件发送失败，请重试")
		return
	}
	w.WriteHeader(204)
}

func (a *API) confirmRecoveryEmail(w http.ResponseWriter, r *http.Request) {
	st, ok := a.recoveryStore(w)
	if !ok {
		return
	}
	var in struct{ Code string }
	if decodeJSON(w, r, &in) != nil {
		return
	}
	err := st.ConfirmRecoveryBinding(r.Context(), currentUser(r).ID, digest(strings.TrimSpace(in.Code)))
	var pgerr *pgconn.PgError
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 400, "invalid_code", "验证码无效或已过期")
	case errors.As(err, &pgerr) && pgerr.Code == "23505":
		writeError(w, 409, "email_taken", "邮箱已被使用")
	case err != nil:
		a.internalError(w, r, err)
	default:
		a.logger.Info("Recovery email verified", "user_id", currentUser(r).ID)
		w.WriteHeader(204)
	}
}
