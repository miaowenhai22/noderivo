package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

// The gateway receives only a scoped browser capability. Console session
// cookies, Agent credentials and application response bodies stay out of RPC.
type edgeRequest struct {
	Resource string
	Cookie   string
	Session  string
	Request  string
	Handoff  string
	Upgrade  bool
}

type edgeReply struct {
	DialError string `json:",omitempty"`
	Session   string
	Request   string
	Target    string
	Cookie    string
	Path      string
	Ticket    string
	Expires   time.Time
	Status    int
}

func (a *API) gatewayKeyOK(key string) bool {
	for _, route := range a.gateways {
		if subtle.ConstantTimeCompare([]byte(route.Key), []byte(key)) == 1 {
			return true
		}
	}
	return false
}
func (a *API) assignedEdge(s *accessSession, key string) bool {
	if s == nil {
		return false
	}
	route, ok := a.availableGateways(s.workspaceID)[s.gatewayOrigin]
	return ok && route.Zone != "" && subtle.ConstantTimeCompare([]byte(route.Key), []byte(key)) == 1
}
func (a *API) edgeInput(w http.ResponseWriter, r *http.Request) (edgeRequest, bool) {
	var input edgeRequest
	if !a.gatewayKeyOK(bearerToken(r.Header.Get("Authorization"))) {
		http.Error(w, "unauthorized", 401)
		return input, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if decodeJSON(w, r, &input) != nil {
		return input, false
	}
	return input, true
}
func (a *API) gatewayBootstrap(w http.ResponseWriter, r *http.Request) {
	in, ok := a.edgeInput(w, r)
	if !ok {
		return
	}
	a.access.mu.Lock()
	s := a.access.sessions[in.Session]
	allowed := a.assignedEdge(s, bearerToken(r.Header.Get("Authorization")))
	a.access.mu.Unlock()
	if !allowed {
		http.Error(w, "denied", 403)
		return
	}
	s, cookie, path, ok := a.access.consumeHandoff(in.Session, in.Resource, in.Handoff, time.Now())
	if !ok {
		http.Error(w, "denied", 401)
		return
	}
	if _, err := a.validateAccess(r.Context(), s); err != nil {
		http.Error(w, "denied", 401)
		return
	}
	writeJSON(w, 200, edgeReply{Cookie: cookie, Path: path, Expires: s.expires})
}
func (a *API) gatewayPermit(w http.ResponseWriter, r *http.Request) {
	key := bearerToken(r.Header.Get("Authorization"))
	if !a.gatewayKeyOK(key) {
		http.Error(w, "unauthorized", 401)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(4096)
	timeout, stop := context.WithTimeout(r.Context(), 5*time.Second)
	var in edgeRequest
	err = wsjson.Read(timeout, c, &in)
	stop()
	if err != nil {
		return
	}
	lifetime := 5 * time.Minute
	if in.Upgrade {
		lifetime = time.Hour
	}
	s, id, ctx, cancel, err := a.authorizeAccess(r.Context(), in.Resource, in.Cookie, lifetime)
	if err != nil {
		status := 401
		if errors.Is(err, errAccessLimit) {
			status = 429
		}
		if errors.Is(err, errAccessOffline) {
			status = 503
		}
		wsjson.Write(r.Context(), c, edgeReply{Status: status})
		return
	}
	defer cancel()
	defer a.finishAccess(s, id)
	if !a.assignedEdge(s, key) {
		return
	}
	a.access.mu.Lock()
	target, _ := json.Marshal([]any{s.targetServiceID, s.targetNodeID, s.targetEndpoint})
	a.access.mu.Unlock()
	if wsjson.Write(ctx, c, edgeReply{Status: 200, Session: s.id, Request: id, Target: digest(string(target)), Expires: s.expires}) != nil {
		return
	}
	// A cancelled authorization interrupts Read, closing the peer's request.
	for {
		var touched bool
		limit, done := context.WithTimeout(ctx, 12*time.Second)
		err = wsjson.Read(limit, c, &touched)
		done()
		if err != nil {
			return
		}
		if touched {
			a.access.touch(s)
		}
		if wsjson.Write(ctx, c, true) != nil {
			return
		}
	}
}

func (a *API) gatewayWebDial(w http.ResponseWriter, r *http.Request) {
	in, ok := a.edgeInput(w, r)
	if !ok {
		return
	}
	a.access.mu.Lock()
	s := a.access.sessions[in.Session]
	allowed := a.assignedEdge(s, bearerToken(r.Header.Get("Authorization"))) && s.activeCancel[in.Request] != nil
	a.access.mu.Unlock()
	if !allowed {
		http.Error(w, "expired", 403)
		return
	}
	authStartedAt := time.Now()
	user, err := a.validateAccess(r.Context(), s)
	if err != nil {
		http.Error(w, "expired", 403)
		return
	}
	target, err := a.prepareWebDial(r.Context(), domain.User{ID: user.ID, WorkspaceID: user.WorkspaceID}, s.resourceID, authStartedAt, s.id, 0)
	if err != nil {
		http.Error(w, "target unavailable", 503)
		return
	}
	if target.Gateway == nil || target.Gateway.Origin != s.gatewayOrigin {
		if st, e := a.webAccessStore(); e == nil {
			a.finalizeWebDialFailure(st, target.AuditID, "gateway_changed")
		}
		http.Error(w, "gateway changed", 403)
		return
	}
	res, err := a.tunnels.Create(tunnel.CreateInput{WorkspaceID: target.WorkspaceID, Gateway: target.Gateway, NodeID: target.NodeID, ServiceID: target.ServiceID, ResourceID: target.ResourceID, AuditID: target.AuditID, UserID: target.UserID, Endpoint: target.Endpoint, AuthenticatedAt: target.AuthenticatedAt, RelayURL: "/api/tunnels/relay"})
	if err != nil {
		if res.SessionID == "" {
			if st, e := a.webAccessStore(); e == nil {
				a.finalizeWebDialFailure(st, target.AuditID, webDialFailureReason(err))
			}
		}
		if errors.Is(err, tunnel.ErrOfficialQuota) {
			http.Error(w, "official workspace quota reached", 429)
			return
		}
		if errors.Is(err, tunnel.ErrWebLimit) || errors.Is(err, tunnel.ErrWebRateLimit) {
			writeJSON(w, http.StatusTooManyRequests, edgeReply{DialError: webDialFailureReason(err)})
			return
		}
		http.Error(w, "transport unavailable", 503)
		return
	}
	writeJSON(w, 200, edgeReply{Session: res.SessionID, Ticket: res.CLITicket})
}
