package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miaonex/noderivo/server/internal/store"
)

func (a *API) governanceStore(w http.ResponseWriter) (store.WorkspaceGovernanceStore, bool) {
	s, ok := a.store.(store.WorkspaceGovernanceStore)
	if !ok {
		writeError(w, 503, "unavailable", "Workspace governance is unavailable")
	}
	return s, ok
}

func (a *API) listManagedWorkspaces(w http.ResponseWriter, r *http.Request) {
	s, ok := a.governanceStore(w)
	if !ok {
		return
	}
	items, err := s.ManagedWorkspaces(r.Context(), currentUser(r).ID)
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "owner_recovery_enabled": a.allowOwnerRecovery})
}

func (a *API) recentGovernanceLogin(w http.ResponseWriter, r *http.Request) bool {
	_, session, err := a.consoleAuthSession(r)
	if err == nil && (time.Since(session.AuthenticatedAt) < 10*time.Minute || recentPasskey(session)) {
		return true
	}
	writeError(w, 403, "recent_login_required", "请重新登录或完成 Passkey 验证，再执行空间治理操作")
	return false
}

func (a *API) createWorkspace(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string
		Owner   string `json:"owner_id"`
		Request string `json:"request_id"`
	}
	if decodeJSON(w, r, &in) != nil {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 || !resourceIDPattern.MatchString(in.Owner) || !resourceIDPattern.MatchString(in.Request) {
		writeError(w, 400, "invalid_workspace", "名称、负责人或请求标识无效")
		return
	}
	s, ok := a.governanceStore(w)
	if !ok {
		return
	}
	id, err := s.CreateWorkspace(r.Context(), currentUser(r).ID, in.Owner, in.Name, in.Request)
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, 201, map[string]string{"id": id})
}

func (a *API) changeWorkspaceOwner(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	user := currentUser(r)
	var in struct {
		Action, Reason string
		Target         string `json:"target_id"`
		Expected       string `json:"expected_owner_id"`
	}
	if decodeJSON(w, r, &in) != nil {
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	recovery := strings.HasPrefix(r.URL.Path, "/api/v1/admin/")
	if recovery && !a.allowOwnerRecovery {
		writeError(w, 403, "recovery_disabled", "本实例已关闭平台恢复负责人")
		return
	}
	if !resourceIDPattern.MatchString(id) || utf8.RuneCountInString(in.Reason) > 500 ||
		(recovery && (in.Action != "recover" || in.Reason == "" || !resourceIDPattern.MatchString(in.Expected))) || (!recovery && (id != user.WorkspaceID || (in.Action != "offer" && in.Action != "cancel" && in.Action != "accept"))) ||
		((in.Action == "offer" || recovery) && !resourceIDPattern.MatchString(in.Target)) {
		writeError(w, 400, "invalid_transfer", "空间、接收人或操作无效")
		return
	}
	if !recovery && !a.recentGovernanceLogin(w, r) {
		return
	}
	s, ok := a.governanceStore(w)
	if !ok {
		return
	}
	old, err := s.ChangeWorkspaceOwner(r.Context(), id, user.ID, in.Action, in.Target, in.Reason, in.Expected)
	if handleStoreError(w, err) {
		return
	}
	if recovery || in.Action == "accept" {
		a.access.revokeWhere(func(s *accessSession) bool { return s.workspaceID == id })
		a.tunnels.CloseWorkspaceWeb(id)
	}
	if recovery {
		a.revokeWorkspaceUser(id, old)
	}
	w.WriteHeader(204)
}

func (a *API) SetOwnerRecoveryEnabled(enabled bool) { a.allowOwnerRecovery = enabled }

func (a *API) deleteUnusedWorkspace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !resourceIDPattern.MatchString(id) {
		writeError(w, 400, "invalid_workspace", "空间标识无效")
		return
	}
	s, ok := a.governanceStore(w)
	if !ok {
		return
	}
	err := s.DeleteUnusedWorkspace(r.Context(), currentUser(r).ID, id)
	if errors.Is(err, store.ErrWorkspaceConflict) {
		writeError(w, 409, "workspace_in_use", "只能删除可确认从未使用的空空间")
		return
	}
	if !handleStoreError(w, err) {
		w.WriteHeader(http.StatusNoContent)
	}
}
