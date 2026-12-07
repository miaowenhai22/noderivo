package httpapi

import (
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
)

func (a *API) adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r).Role != "admin" {
			writeError(w, http.StatusForbidden, "forbidden", "admin role required")
			return
		}
		if r.Method != http.MethodGet && !a.recentGovernanceLogin(w, r) {
			return
		}
		if a.requireAdminEmail && !strings.HasPrefix(r.URL.Path, "/api/v1/admin/mail") {
			st, ok := a.recoveryStore(w)
			if !ok {
				return
			}
			email, err := st.RecoveryEmail(r.Context(), currentUser(r).ID)
			if err != nil {
				a.internalError(w, r, err)
				return
			}
			if email == "" {
				writeError(w, 403, "verified_email_required", "请先在「账户与安全」验证恢复邮箱")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func validAccountPassword(password string) bool { return len(password) >= 8 && len(password) <= 72 }
func validUsername(username string) bool {
	return username != "" && len(username) <= 100 && utf8.ValidString(username) && !strings.ContainsAny(username, "\r\n\t")
}
func validAccountEmail(email string) bool {
	if email == "" {
		return true
	}
	if len(email) > 254 || strings.ContainsAny(email, "\r\n\t ") {
		return false
	}
	address, err := mail.ParseAddress(email)
	return err == nil && address.Name == "" && address.Address == email
}

func (a *API) listUsers(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListUsers(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) createUser(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username string `json:"username"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	if !validUsername(input.Username) || !validAccountPassword(input.Password) || !validAccountEmail(input.Email) {
		writeError(w, http.StatusBadRequest, "invalid_account", "username or password is invalid")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	user, err := a.store.CreateUser(r.Context(), input.Username, input.Email, string(hash))
	if err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			if pgerr.ConstraintName == "users_email_unique" {
				writeError(w, http.StatusConflict, "email_taken", "email already exists")
				return
			}
			writeError(w, http.StatusConflict, "username_taken", "username already exists")
			return
		}
		a.internalError(w, r, err)
		return
	}
	a.logger.Info("Account created", "actor_id", currentUser(r).ID, "user_id", user.ID, "status", user.Status)
	writeJSON(w, http.StatusCreated, user)
}

func (a *API) setUserEmail(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	if !validAccountEmail(input.Email) {
		writeError(w, http.StatusBadRequest, "invalid_email", "email is invalid")
		return
	}
	user, err := a.store.SetUserEmail(r.Context(), r.PathValue("id"), input.Email)
	if err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.ConstraintName == "users_email_unique" {
			writeError(w, http.StatusConflict, "email_taken", "email already exists")
			return
		}
		if handleStoreError(w, err) {
			return
		}
	}
	a.logger.Info("Account email updated", "actor_id", currentUser(r).ID, "user_id", user.ID, "status", user.Status)
	writeJSON(w, http.StatusOK, user)
}

func (a *API) setUserStatus(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Status          string `json:"status"`
		EmergencyReason string `json:"emergency_reason"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	if input.Status != "active" && input.Status != "disabled" {
		writeError(w, http.StatusBadRequest, "invalid_status", "status must be active or disabled")
		return
	}
	var user domain.User
	var err error
	if input.EmergencyReason != "" {
		reason := strings.TrimSpace(input.EmergencyReason)
		if input.Status != "disabled" || reason == "" || utf8.RuneCountInString(reason) > 500 {
			writeError(w, 400, "invalid_reason", "请填写停用原因")
			return
		}
		s, ok := a.governanceStore(w)
		if !ok {
			return
		}
		user, err = s.FreezeWorkspaceOwner(r.Context(), currentUser(r).ID, r.PathValue("id"), reason)
	} else {
		user, err = a.store.SetUserStatus(r.Context(), r.PathValue("id"), input.Status)
	}
	if handleStoreError(w, err) {
		return
	}
	if input.Status == "disabled" {
		a.tunnels.CloseUser(user.ID, "account_disabled")
		a.access.revokeUser(user.ID)
	}
	a.logger.Info("Account status changed", "actor_id", currentUser(r).ID, "user_id", user.ID, "status", user.Status)
	writeJSON(w, http.StatusOK, user)
}

func (a *API) resetUserPassword(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	if !validAccountPassword(input.Password) {
		writeError(w, http.StatusBadRequest, "invalid_password", "password must be 8 to 72 bytes")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	user, err := a.store.ResetUserPassword(r.Context(), r.PathValue("id"), string(hash))
	if handleStoreError(w, err) {
		return
	}
	a.tunnels.CloseUser(user.ID, "password_changed")
	a.access.revokeUser(user.ID)
	a.logger.Info("Account password reset", "actor_id", currentUser(r).ID, "user_id", user.ID, "status", user.Status)
	writeJSON(w, http.StatusOK, user)
}

func (a *API) changePassword(w http.ResponseWriter, r *http.Request) {
	var input struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	if !validAccountPassword(input.NewPassword) {
		writeError(w, http.StatusBadRequest, "invalid_password", "password must be 8 to 72 bytes")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	user := currentUser(r)
	if err := a.store.ChangePassword(r.Context(), user.ID, input.CurrentPassword, string(hash)); err != nil {
		if errors.Is(err, store.ErrInvalidCredentials) {
			writeError(w, http.StatusUnauthorized, "invalid_credentials", "current password is incorrect")
			return
		}
		if handleStoreError(w, err) {
			return
		}
	}
	a.tunnels.CloseUser(user.ID, "password_changed")
	a.access.revokeUser(user.ID)
	a.clearCookie(w, sessionCookie, true)
	a.clearCookie(w, csrfCookie, false)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listAudits(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListTunnelAudits(r.Context(), 100)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
