package httpapi

import (
	"net/http"
	"strings"

	"github.com/miaonex/noderivo/server/internal/store"
)

func (a *API) workspaceMembershipStore(w http.ResponseWriter) (store.WorkspaceMembershipStore, bool) {
	ws, ok := a.store.(store.WorkspaceMembershipStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", "Workspace membership is unavailable")
	}
	return ws, ok
}

func (a *API) listAccessibleWorkspaces(w http.ResponseWriter, r *http.Request) {
	ws, ok := a.workspaceMembershipStore(w)
	if !ok {
		return
	}
	items, err := ws.ListAccessibleWorkspaces(r.Context(), currentUser(r).ID)
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active_workspace_id": currentUser(r).WorkspaceID, "items": items})
}

func (a *API) switchWorkspace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		return
	}
	if !resourceIDPattern.MatchString(body.WorkspaceID) {
		writeError(w, http.StatusBadRequest, "invalid_workspace", "invalid Workspace ID")
		return
	}
	ws, ok := a.workspaceMembershipStore(w)
	if !ok {
		return
	}
	cookie, _ := r.Cookie(sessionCookie)
	if cookie == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	hash := digest(cookie.Value)
	user := currentUser(r)
	if handleStoreError(w, ws.SetSessionWorkspace(r.Context(), hash, user.ID, body.WorkspaceID)) {
		return
	}
	a.access.revokeConsole(hash)
	// The old request scope cannot read a newly selected membership through RLS.
	session, err := a.store.GetSession(store.WithWorkspace(r.Context(), ""), hash)
	if handleStoreError(w, err) {
		return
	}
	a.logger.Info("Console Workspace switched", "user_id", user.ID, "from_workspace_id", user.WorkspaceID, "workspace_id", session.User.WorkspaceID)
	writeJSON(w, http.StatusOK, map[string]any{"user": session.User})
}

func (a *API) listWorkspaceMembers(w http.ResponseWriter, r *http.Request) {
	workspaceID := r.PathValue("id")
	if !resourceIDPattern.MatchString(workspaceID) || workspaceID != currentUser(r).WorkspaceID {
		writeError(w, http.StatusNotFound, "not_found", "Workspace not found")
		return
	}
	ws, ok := a.workspaceMembershipStore(w)
	if !ok {
		return
	}
	items, err := ws.ListWorkspaceMembers(r.Context(), workspaceID, currentUser(r).ID)
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) addWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	workspaceID := r.PathValue("id")
	if !resourceIDPattern.MatchString(workspaceID) || workspaceID != currentUser(r).WorkspaceID {
		writeError(w, http.StatusNotFound, "not_found", "Workspace not found")
		return
	}
	var body struct {
		Username string `json:"username"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		return
	}
	body.Username = strings.TrimSpace(body.Username)
	if !validUsername(body.Username) {
		writeError(w, http.StatusBadRequest, "invalid_username", "invalid username")
		return
	}
	ws, ok := a.workspaceMembershipStore(w)
	if !ok {
		return
	}
	member, err := ws.AddWorkspaceMember(r.Context(), workspaceID, currentUser(r).ID, body.Username)
	if handleStoreError(w, err) {
		return
	}
	a.logger.Info("Workspace member added", "owner_user_id", currentUser(r).ID, "workspace_id", workspaceID, "member_user_id", member.UserID)
	writeJSON(w, http.StatusCreated, member)
}

func (a *API) revokeWorkspaceUser(workspaceID, userID string) {
	a.access.revokeWhere(func(s *accessSession) bool { return s.workspaceID == workspaceID && s.userID == userID })
	a.tunnels.CloseWorkspaceUser(workspaceID, userID, "member_removed")
}

func (a *API) removeWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	workspaceID, memberID := r.PathValue("id"), r.PathValue("user_id")
	if workspaceID != currentUser(r).WorkspaceID || !resourceIDPattern.MatchString(workspaceID) || !resourceIDPattern.MatchString(memberID) {
		writeError(w, http.StatusNotFound, "not_found", "Workspace member not found")
		return
	}
	ws, ok := a.workspaceMembershipStore(w)
	if !ok {
		return
	}
	if handleStoreError(w, ws.RemoveWorkspaceMember(r.Context(), workspaceID, currentUser(r).ID, memberID)) {
		return
	}
	a.revokeWorkspaceUser(workspaceID, memberID)
	a.logger.Info("Workspace member removed", "owner_user_id", currentUser(r).ID, "workspace_id", workspaceID, "member_user_id", memberID)
	w.WriteHeader(http.StatusNoContent)
}
