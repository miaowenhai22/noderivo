package httpapi

import (
	"net/http"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
)

// The Controller and PostgreSQL clocks can differ slightly. Step-up remains
// bounded by the normal freshness window, with only a small future tolerance.
const stepUpClockSkew = 30 * time.Second

func passkeyFreshAt(session domain.Session, now time.Time, freshness time.Duration) bool {
	return session.StepUpAt != nil && session.StepUpFactor != nil && *session.StepUpFactor == "webauthn_uv" &&
		!session.StepUpAt.After(now.Add(stepUpClockSkew)) && now.Sub(*session.StepUpAt) < freshness
}

func accessPolicyLimits(level string) (idle, absolute, recent time.Duration) {
	switch level {
	case "protected":
		return 15 * time.Minute, time.Hour, 15 * time.Minute
	case "sensitive":
		return 5 * time.Minute, 15 * time.Minute, 5 * time.Minute
	default:
		return accessIdleTTL, accessAbsoluteTTL, 0
	}
}

func accessPolicySatisfied(level string, session domain.Session, now time.Time) bool {
	if level == "standard" {
		return true
	}
	_, _, freshness := accessPolicyLimits(level)
	return passkeyFreshAt(session, now, freshness)
}

func (a *API) policyStore(w http.ResponseWriter) (store.AccessPolicyStore, bool) {
	ps, ok := a.store.(store.AccessPolicyStore)
	if !ok {
		writeError(w, 503, "policy_unavailable", "Resource access policy is unavailable")
		return nil, false
	}
	return ps, true
}

func (a *API) getResourceAccessPolicy(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.policyStore(w)
	if !ok {
		return
	}
	policy, err := ps.GetResourceAccessPolicy(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, 200, policy)
}

func (a *API) setResourceAccessPolicy(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.policyStore(w)
	if !ok {
		return
	}
	var input struct {
		Level string `json:"level"`
	}
	if err := decodeJSONLimit(w, r, &input, 1024); err != nil {
		return
	}
	if input.Level != "standard" && input.Level != "protected" && input.Level != "sensitive" {
		writeError(w, 400, "invalid_policy", "invalid access policy")
		return
	}
	previous, err := ps.GetResourceAccessPolicy(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	if previous.WorkspaceID != currentUser(r).WorkspaceID || currentUser(r).WorkspaceRole != "owner" {
		writeError(w, 403, "forbidden", "Workspace owner required")
		return
	}
	if previous.Level == input.Level {
		writeJSON(w, 200, previous)
		return
	}
	_, authSession, err := a.consoleAuthSession(r)
	if err != nil || !recentPasskey(authSession) {
		writeError(w, 403, "step_up_required", "verify a Passkey before changing Resource policy")
		return
	}
	serviceIDs, err := ps.ResourceServiceIDs(r.Context(), previous.ResourceID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	policy, err := ps.SetResourceAccessPolicy(r.Context(), previous.ResourceID, currentUser(r).ID, input.Level)
	if handleStoreError(w, err) {
		return
	}
	a.access.revokeResource(previous.ResourceID)
	for _, id := range serviceIDs {
		a.tunnels.CloseService(id, "resource_revoked")
	}
	a.logger.Info("Resource access policy changed", "user_id", currentUser(r).ID, "workspace_id", policy.WorkspaceID, "resource_id", policy.ResourceID, "old_level", previous.Level, "new_level", policy.Level, "revision", policy.Revision)
	writeJSON(w, 200, policy)
}

// Until a device-bound browser-approved Grant exists, a CLI identity token is
// sufficient only for Standard. This check is repeated at every entry that
// can create a connection, including the legacy direct-SSH audit endpoint.
func (a *API) allowStandardCLIService(w http.ResponseWriter, r *http.Request, serviceID string) bool {
	level, ok := a.servicePolicy(w, r, serviceID)
	if !ok {
		return false
	}
	if level != "standard" {
		writeError(w, 403, "step_up_required", "this Resource requires a browser-approved Passkey Grant")
		return false
	}
	return true
}

func (a *API) servicePolicy(w http.ResponseWriter, r *http.Request, serviceID string) (string, bool) {
	ps, ok := a.policyStore(w)
	if !ok {
		return "", false
	}
	level, err := ps.GetServiceAccessPolicy(r.Context(), serviceID)
	if err != nil {
		if handleStoreError(w, err) {
			return "", false
		}
		a.internalError(w, r, err)
		return "", false
	}
	return level, true
}
