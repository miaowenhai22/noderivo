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
	LimitReason string `json:",omitempty"`
	Official    bool   `json:",omitempty"`
	DialError   string `json:",omitempty"`
	Session     string
	Request     string
	Target      string
	Cookie      string
	Path        string
	Ticket      string
	Expires     time.Time
	Status      int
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
	_, ok := a.edgeGateway(s, key)
	return ok
}
func (a *API) edgeGateway(s *accessSession, key string) (tunnel.Gateway, bool) {
	if s != nil {
		routes := a.availableGateways(s.workspaceID)
		if route, ok := routes[s.gatewayOrigin]; ok && route.Zone != "" {
			for _, g := range routes {
				if !g.NoIngress && route.SameNetwork(g) && subtle.ConstantTimeCompare([]byte(g.Key), []byte(key)) == 1 {
					return g, true
				}
			}
		}
	}
	return tunnel.Gateway{}, false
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
	edge, allowed := a.edgeGateway(s, bearerToken(r.Header.Get("Authorization")))
	a.access.mu.Unlock()
	if !allowed {
		http.Error(w, "denied", 403)
		return
	}
	if a.scheduler.get(edge).Maintenance {
		http.Error(w, "maintenance", 503)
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
		status := permitStatus(err)
		wsjson.Write(r.Context(), c, edgeReply{Status: status})
		return
	}
	defer cancel()
	defer a.finishAccess(s, id)
	edge, ok := a.edgeGateway(s, key)
	if !ok {
		return
	}
	if a.scheduler.get(edge).Maintenance {
		wsjson.Write(ctx, c, edgeReply{Status: 503})
		return
	}
	a.access.mu.Lock()
	target := s.bindGrant(ctx, id, in.Upgrade, key)
	a.access.mu.Unlock()
	if wsjson.Write(ctx, c, edgeReply{Status: 200, Session: s.id, Request: id, Target: target, Expires: s.expires}) != nil {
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
	key := bearerToken(r.Header.Get("Authorization"))
	ingress, ok := a.edgeGateway(s, key)
	allowed := ok && s.activeCancel[in.Request] != nil
	if allowed {
		g, bound := s.grants[in.Request]
		allowed = bound && !g.consumed && g.ingress == digest(key) && g.upgrade == in.Upgrade && g.target == s.targetDigest()
		if allowed {
			g.consumed = true
			s.grants[in.Request] = g
		}
	}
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
	a.access.mu.Lock()
	grant, bound := s.grants[in.Request]
	live := bound && grant.ctx.Err() == nil && a.access.sessions[s.id] == s && s.activeCancel[in.Request] != nil && r.Context().Err() == nil
	valid := live &&
		s.targetNodeID == target.NodeID && s.targetServiceID == target.ServiceID && s.targetEndpoint == target.Endpoint &&
		grant.target == s.targetDigest() && grant.upgrade == in.Upgrade
	a.access.mu.Unlock()
	if !valid {
		if st, e := a.webAccessStore(); e == nil {
			// A pooled connection can become available while Transport
			// is still dialing. Distinguish a released grant from a move.
			reason := "target_changed"
			if !live {
				reason = "permit_expired"
			}
			a.finalizeWebDialFailure(st, target.AuditID, reason)
		}
		http.Error(w, "permit expired", 403)
		return
	}
	if target.Gateway == nil || target.Gateway.Origin != s.gatewayOrigin {
		if st, e := a.webAccessStore(); e == nil {
			a.finalizeWebDialFailure(st, target.AuditID, "gateway_changed")
		}
		http.Error(w, "gateway changed", 403)
		return
	}
	dest, choice, err := a.agentGateway(r.Context(), target.WorkspaceID, target.NodeID, target.Gateway)
	if err != nil {
		if st, e := a.webAccessStore(); e == nil {
			a.finalizeWebDialFailure(st, target.AuditID, "gateway_unavailable")
		}
		http.Error(w, "gateway unavailable", 503)
		return
	}
	op := "http"
	if in.Upgrade {
		op = "websocket"
	}
	setup, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(grant.ctx, cancel)
	defer stop()
	res, err := a.tunnels.Create(tunnel.CreateInput{Setup: setup,
		WorkspaceID: target.WorkspaceID, Gateway: dest,
		Ingress: &ingress, AgentChoice: choice, Operation: op,
		NodeID: target.NodeID, ServiceID: target.ServiceID,
		ResourceID:      target.ResourceID,
		AuditID:         target.AuditID,
		UserID:          target.UserID,
		Endpoint:        target.Endpoint,
		AuthenticatedAt: target.AuthenticatedAt,
		RelayURL:        "/api/tunnels/relay",
	})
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
	if grant.ctx.Err() != nil || setup.Err() != nil {
		a.tunnels.Close(res.SessionID, "web_cancelled")
		http.Error(w, "expired", 403)
		return
	}
	writeJSON(w, 200, edgeReply{Session: res.SessionID, Ticket: res.CLITicket})
}

// The versioned endpoint keeps v1 Gateways usable during a Controller-first rollout.
func (a *API) gatewayPermitV2(w http.ResponseWriter, r *http.Request) {
	key := bearerToken(r.Header.Get("Authorization"))
	if !a.gatewayKeyOK(key) {
		http.Error(w, "unauthorized", 401)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	servePermitChannel(r.Context(), c, func(parent context.Context, wire *permitWire, n uint64, in edgeRequest, touch <-chan struct{}) {
		send := func(reply edgeReply) bool { return wire.send(permitFrame{ID: n, Op: "reply", Reply: &reply}) }
		lifetime := 5 * time.Minute
		if in.Upgrade {
			lifetime = time.Hour
		}
		s, id, ctx, cancel, err := a.authorizeAccess(parent, in.Resource, in.Cookie, lifetime)
		if err != nil {
			if parent.Err() == nil {
				send(edgeReply{Status: permitStatus(err), LimitReason: permitLimitReason(err)})
			}
			return
		}
		defer a.finishAccess(s, id)
		defer cancel()
		edge, ok := a.edgeGateway(s, key)
		if !ok {
			send(edgeReply{Status: 403})
			return
		}
		if a.scheduler.get(edge).Maintenance {
			send(edgeReply{Status: 503})
			return
		}
		route := a.availableGateways(s.workspaceID)[s.gatewayOrigin]
		a.access.mu.Lock()
		if a.access.sessions[s.id] != s || ctx.Err() != nil {
			a.access.mu.Unlock()
			send(edgeReply{Status: 401})
			return
		}
		if s.watchers == nil {
			s.watchers = make(map[*permitWire]func() bool)
		}
		if _, ok := s.watchers[wire]; !ok {
			s.watchers[wire] = context.AfterFunc(wire.ctx, func() {
				a.access.mu.Lock()
				delete(s.watchers, wire)
				a.access.mu.Unlock()
			})
		}
		target := s.bindGrant(ctx, id, in.Upgrade, key)
		a.access.mu.Unlock()
		if !send(edgeReply{Status: 200, Session: s.id, Request: id, Target: target, Expires: s.expires, Official: route.Official}) {
			return
		}
		for {
			select {
			case <-ctx.Done():
				if parent.Err() == nil {
					wire.send(permitFrame{ID: n, Op: "revoke"})
				}
				return
			case <-touch:
				a.access.touch(s)
			}
		}
	})
}

// Called with the access registry locked for both protocol versions.
func (s *accessSession) bindGrant(ctx context.Context, id string, upgrade bool, key string) string {
	target := s.targetDigest()
	if s.grants == nil {
		s.grants = make(map[string]webGrant)
	}
	s.grants[id] = webGrant{ctx: ctx, target: target, upgrade: upgrade, ingress: digest(key)}
	return target
}

type webGrant struct {
	ctx      context.Context
	ingress  string
	consumed bool
	target   string
	upgrade  bool
}

func (s *accessSession) targetDigest() string {
	target, _ := json.Marshal([]any{s.targetServiceID, s.targetNodeID, s.targetEndpoint})
	return digest(string(target))
}

func permitLimitReason(err error) string {
	switch {
	case errors.Is(err, errAccessWaitTimeout):
		return "session_wait_timeout"
	case errors.Is(err, errAccessLimit):
		return "session_queue_full"
	default:
		return ""
	}
}

func permitStatus(err error) int {
	switch {
	case errors.Is(err, errAccessLimit):
		return 429
	case errors.Is(err, errAccessOffline), errors.Is(err, errAccessCheckUnavailable):
		return 503
	default:
		return 401
	}
}
