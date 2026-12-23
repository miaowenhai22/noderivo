package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/id"
	"github.com/miaonex/noderivo/server/internal/store"
	serverTunnel "github.com/miaonex/noderivo/server/internal/tunnel"
)

const accessCookie = "__Host-nd_access"

const (
	accessHandoffTTL  = 30 * time.Second
	accessIdleTTL     = 30 * time.Minute
	accessAbsoluteTTL = 8 * time.Hour
)

var errAccessLimit = errors.New("web access concurrency limit")
var errAccessWaitTimeout = errors.Join(errAccessLimit, context.DeadlineExceeded)
var errAccessCreateRate = errors.New("web access session creation rate limit")
var errAccessCheckUnavailable = errors.New("authorization check temporarily unavailable")
var errAccessOffline = errors.New("web access Agent offline")

var resourceHostPattern = regexp.MustCompile(`^r-([0-9a-f]{32})$`)
var resourceIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type accessSession struct {
	routingNode                                                                            string // placement hint only, never used for authorization
	watchers                                                                               map[*permitWire]func() bool
	grants                                                                                 map[string]webGrant
	link                                                                                   *permitLink
	generation                                                                             string
	gatewayOrigin                                                                          string
	id, resourceID, workspaceID, userID, consoleHash, cookieHash, cookieValue, handoffHash string
	revision                                                                               int64
	policyRevision                                                                         int64
	policyLevel                                                                            string
	idleTTL                                                                                time.Duration
	expires, handoffExpires, lastUsed                                                      time.Time
	active                                                                                 int
	pending                                                                                int
	activeCancel                                                                           map[string]context.CancelFunc
	slots                                                                                  chan struct{}
	revoked                                                                                chan struct{}
	jar                                                                                    http.CookieJar
	transport                                                                              *http.Transport
	targetServiceID, targetNodeID                                                          string
	targetEndpoint                                                                         protocol.ServiceEndpoint
	landingPath                                                                            string
	extraHandoffs                                                                          map[string]accessHandoff
	extraCookieHashes                                                                      []string
	bootstrapped                                                                           bool
}
type accessHandoff struct {
	cookie      string
	expires     time.Time
	landingPath string
}
type accessRegistry struct {
	mu       sync.Mutex
	sessions map[string]*accessSession
}

type boundedJar struct {
	mu   sync.Mutex
	jar  *cookiejar.Jar
	seen map[string]struct{}
}

func newBoundedJar() (*boundedJar, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &boundedJar{jar: jar, seen: make(map[string]struct{})}, nil
}
func (b *boundedJar) Cookies(u *url.URL) []*http.Cookie {
	b.mu.Lock()
	defer b.mu.Unlock()
	secureURL := *u
	secureURL.Scheme = "https"
	return b.jar.Cookies(&secureURL)
}
func (b *boundedJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	b.mu.Lock()
	defer b.mu.Unlock()
	accepted := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		key := c.Name + "\x00" + c.Domain + "\x00" + c.Path
		if len(c.Name)+len(c.Value) > 4096 {
			continue
		}
		if _, ok := b.seen[key]; !ok {
			if len(b.seen) >= 32 {
				continue
			}
			b.seen[key] = struct{}{}
		}
		accepted = append(accepted, c)
	}
	secureURL := *u
	secureURL.Scheme = "https"
	b.jar.SetCookies(&secureURL, accepted)
}

func newAccessRegistry() *accessRegistry {
	return &accessRegistry{sessions: make(map[string]*accessSession)}
}

// register reuses a session only within the same login,
// workspace, Resource and HTTP Profile revision. The lock also serializes
// concurrent opens, so one Resource cannot consume multiple session slots.
func (a *accessRegistry) register(fresh *accessSession, now time.Time, allowNew func() bool) (*accessSession, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(now)
	for _, s := range a.sessions {
		if s.gatewayOrigin != fresh.gatewayOrigin || s.userID != fresh.userID || s.consoleHash != fresh.consoleHash || s.workspaceID != fresh.workspaceID || s.resourceID != fresh.resourceID || s.revision != fresh.revision || s.policyRevision != fresh.policyRevision || s.policyLevel != fresh.policyLevel {
			continue
		}
		if s.extraHandoffs == nil {
			s.extraHandoffs = make(map[string]accessHandoff)
		}
		for hash, handoff := range s.extraHandoffs {
			if now.After(handoff.expires) {
				delete(s.extraHandoffs, hash)
			}
		}
		if len(s.extraHandoffs) >= 64 {
			return nil, false, errAccessLimit
		}
		s.extraHandoffs[fresh.handoffHash] = accessHandoff{cookie: fresh.cookieValue, expires: fresh.handoffExpires, landingPath: fresh.landingPath}
		s.lastUsed = now
		return s, true, nil
	}
	if allowNew != nil && !allowNew() {
		return nil, false, errAccessCreateRate
	}
	a.sessions[fresh.id] = fresh
	return fresh, false, nil
}
func (a *accessRegistry) prune(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(now)
}
func (a *accessRegistry) pruneLocked(now time.Time) {
	for key, s := range a.sessions {
		if s.handoffHash != "" && !now.Before(s.handoffExpires) {
			s.handoffHash = ""
			s.cookieValue = ""
		}
		for hash, handoff := range s.extraHandoffs {
			if !now.Before(handoff.expires) {
				delete(s.extraHandoffs, hash)
			}
		}
		if !now.Before(s.expires) || now.Sub(s.lastUsed) > s.effectiveIdleTTL() || (!s.bootstrapped && !now.Before(s.handoffExpires) && len(s.extraHandoffs) == 0) {
			a.revokeLocked(key, s)
		}
	}
}
func (a *API) RunAccessCleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.access.prune(now)
			if ps, ok := a.store.(store.PasskeyStore); ok {
				cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := ps.DeleteExpiredPasskeyChallenges(cleanupCtx); err != nil && a.logger != nil {
					a.logger.Warn("clean expired Passkey challenges", "error", err)
				}
				cancel()
			}
			if gs, ok := a.store.(store.CLIAccessGrantStore); ok {
				cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := gs.DeleteExpiredCLIAccessGrants(cleanupCtx); err != nil && a.logger != nil {
					a.logger.Warn("clean expired CLI Grants", "error", err)
				}
				cancel()
			}
		}
	}
}
func (a *accessRegistry) revokeLocked(key string, s *accessSession) {
	for wire, stop := range s.watchers {
		if stop() {
			go wire.send(permitFrame{Op: "invalidate", Session: s.id})
		}
		delete(s.watchers, wire)
	}
	if s.revoked != nil {
		close(s.revoked)
	}
	for _, cancel := range s.activeCancel {
		cancel()
	}
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
	delete(a.sessions, key)
}
func (a *accessRegistry) consumeHandoff(sid, rid, code string, now time.Time) (*accessSession, string, string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[sid]
	if s == nil || s.resourceID != rid || now.After(s.expires) || now.Sub(s.lastUsed) > s.effectiveIdleTTL() {
		return nil, "", "", false
	}
	hash := digest(code)
	if s.handoffHash != "" && now.Before(s.handoffExpires) && subtle.ConstantTimeCompare([]byte(s.handoffHash), []byte(hash)) == 1 {
		s.handoffHash = ""
		s.bootstrapped = true
		s.lastUsed = now
		cookie := s.cookieValue
		s.cookieValue = ""
		return s, cookie, s.landingPath, true
	}
	if handoff, ok := s.extraHandoffs[hash]; ok && now.Before(handoff.expires) {
		delete(s.extraHandoffs, hash)
		s.bootstrapped = true
		s.lastUsed = now
		s.extraCookieHashes = append(s.extraCookieHashes, digest(handoff.cookie))
		if len(s.extraCookieHashes) > 16 {
			s.extraCookieHashes = s.extraCookieHashes[len(s.extraCookieHashes)-16:]
		}
		return s, handoff.cookie, handoff.landingPath, true
	}
	return nil, "", "", false
}
func (s *accessSession) matchesCookie(hash string) bool {
	match := subtle.ConstantTimeCompare([]byte(s.cookieHash), []byte(hash)) == 1
	for _, candidate := range s.extraCookieHashes {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(hash)) == 1 {
			match = true
		}
	}
	return match
}
func (a *accessRegistry) revokeWhere(match func(*accessSession) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, s := range a.sessions {
		if match(s) {
			a.revokeLocked(k, s)
		}
	}
}
func (a *accessRegistry) revokeConsole(hash string) {
	a.revokeWhere(func(s *accessSession) bool { return s.consoleHash == hash })
}
func (a *accessRegistry) revokeResource(id string) {
	a.revokeWhere(func(s *accessSession) bool { return s.resourceID == id })
}
func (a *accessRegistry) revokeUser(id string) {
	a.revokeWhere(func(s *accessSession) bool { return s.userID == id })
}
func (a *accessRegistry) revokeID(id, userID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[id]
	if s == nil || s.userID != userID {
		return false
	}
	a.revokeLocked(id, s)
	return true
}
func (a *accessRegistry) touch(s *accessSession) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions[s.id] == s {
		s.lastUsed = time.Now()
	}
}
func (a *accessRegistry) idle(s *accessSession) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[s.id] != s || time.Since(s.lastUsed) > s.effectiveIdleTTL()
}

func (s *accessSession) effectiveIdleTTL() time.Duration {
	if s.idleTTL > 0 {
		return s.idleTTL
	}
	return accessIdleTTL
}
func (a *API) SetAccessConfig(consoleOrigin, zone string) error {
	if consoleOrigin == "" && zone == "" {
		return nil
	}
	parsed, err := url.Parse(consoleOrigin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || (parsed.Port() != "" && parsed.Hostname() != "localhost") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" {
		return errors.New("invalid NODERIVO_CONSOLE_ORIGIN")
	}
	zone = strings.ToLower(strings.TrimSuffix(zone, "."))
	if zone == "" || strings.ContainsAny(zone, "/:* ") || !strings.Contains(zone, ".") || strings.HasSuffix(parsed.Hostname(), "."+zone) || parsed.Hostname() == zone {
		return errors.New("invalid NODERIVO_ACCESS_ZONE")
	}
	a.consoleOrigin = consoleOrigin
	a.accessZone = zone
	passkeys, err := webauthn.New(&webauthn.Config{RPID: parsed.Hostname(), RPDisplayName: "Noderivo", RPOrigins: []string{consoleOrigin}})
	if err != nil {
		return err
	}
	a.passkeys = passkeys
	return nil
}
func accessHost(rid, zone string) string { return "r-" + strings.ReplaceAll(rid, "-", "") + "." + zone }

// accessReturnPath accepts a path on the current Resource Origin only. It is
// never used to select a transport destination.
func accessReturnPath(raw string) (string, bool) {
	if len(raw) == 0 || len(raw) > 2048 || raw[0] != '/' || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return "", false
	}
	for _, ch := range raw {
		if ch < 0x20 || ch == 0x7f {
			return "", false
		}
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" || strings.HasPrefix(u.Path, "//") || strings.HasPrefix(u.Path, "/__nd/") || strings.Contains(u.Path, "\\") {
		return "", false
	}
	return u.RequestURI(), true
}

func (a *API) redirectAccessLogin(w http.ResponseWriter, r *http.Request, rid string) bool {
	if r.Method != http.MethodGet || r.Header.Get("Sec-Fetch-Mode") != "navigate" || r.Header.Get("Sec-Fetch-Dest") != "document" || r.Header.Get("Upgrade") != "" {
		return false
	}
	path, ok := accessReturnPath(r.URL.RequestURI())
	if !ok {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, a.consoleOrigin+"/#/open/"+rid+"?path="+url.QueryEscape(path), http.StatusSeeOther)
	return true
}
func resourceFromHost(host, zone string) (string, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !strings.HasSuffix(host, "."+zone) {
		return "", false
	}
	sub := strings.TrimSuffix(host, "."+zone)
	m := resourceHostPattern.FindStringSubmatch(sub)
	if m == nil {
		return "", false
	}
	s := m[1]
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], true
}
func (a *API) isAccessHost(host string) bool {
	if a.accessZone == "" {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if p, _, err := net.SplitHostPort(h); err == nil {
		h = p
	}
	return strings.HasSuffix(h, "."+a.accessZone)
}
func (a *API) listResourceHTTPProfiles(w http.ResponseWriter, r *http.Request) {
	ws, err := a.webAccessStore()
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	lister, ok := ws.(interface {
		ListHTTPProfiles(context.Context) ([]store.HTTPProfile, error)
	})
	if !ok {
		a.internalError(w, r, errors.New("profile listing unavailable"))
		return
	}
	profiles, err := lister.ListHTTPProfiles(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	type item struct {
		ResourceID string `json:"resource_id"`
		Enabled    bool   `json:"enabled"`
		Revision   int64  `json:"revision"`
	}
	out := make([]item, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, item{p.ResourceID, p.Enabled, p.Revision})
	}
	writeJSON(w, 200, out)
}
func (a *API) confirmResourceHTTPProfile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ConfirmHTTP bool `json:"confirm_http"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		return
	}
	if !body.ConfirmHTTP {
		writeError(w, 400, "confirmation_required", "confirm HTTP/1.1 access explicitly")
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	resource, err := product.GetResource(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	if resource.Kind != "tcp" || resource.LegacyServiceID == "" {
		writeError(w, 422, "unsupported_resource", "managed TCP Resource required")
		return
	}
	profile, err := a.confirmResourceHTTP(r.Context(), currentUser(r), resource.ID, resource.LegacyServiceID)
	if handleStoreError(w, err) {
		return
	}
	a.access.revokeResource(resource.ID)
	writeJSON(w, 200, map[string]any{"resource_id": profile.ResourceID, "enabled": true, "revision": profile.Revision})
}
func (a *API) disableResourceHTTPProfile(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	resource, err := product.GetResource(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	if handleStoreError(w, a.disableResourceHTTP(r.Context(), currentUser(r), resource.ID)) {
		return
	}
	a.access.revokeResource(resource.ID)
	w.WriteHeader(204)
}
func (a *API) createWebAccessSession(w http.ResponseWriter, r *http.Request) {
	if a.accessZone == "" {
		writeError(w, 503, "access_unavailable", "web access is not configured")
		return
	}
	requestedPath := ""
	if r.ContentLength != 0 {
		var input struct {
			Path string `json:"path"`
		}
		if err := decodeJSON(w, r, &input); err != nil {
			return
		}
		var valid bool
		requestedPath, valid = accessReturnPath(input.Path)
		if !valid {
			writeError(w, 400, "invalid_path", "a relative Resource path is required")
			return
		}
	}
	rid := r.PathValue("id")
	if !resourceIDPattern.MatchString(rid) {
		writeError(w, 404, "not_found", "resource not found")
		return
	}
	user := currentUser(r)
	ws, err := a.webAccessStore()
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	profile, service, err := ws.GetApprovedHTTPProfile(r.Context(), rid)
	if handleStoreError(w, err) {
		return
	}
	if profile.WorkspaceID != user.WorkspaceID {
		writeError(w, 404, "not_found", "resource not found")
		return
	}
	ps, ok := a.policyStore(w)
	if !ok {
		return
	}
	policy, err := ps.GetResourceAccessPolicy(r.Context(), rid)
	if handleStoreError(w, err) {
		return
	}
	if policy.WorkspaceID != user.WorkspaceID {
		writeError(w, 404, "not_found", "resource not found")
		return
	}
	_, consoleSession, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	if !accessPolicySatisfied(policy.Level, consoleSession, time.Now()) {
		writeError(w, 403, "step_up_required", "Passkey verification required for this Resource")
		return
	}
	if !a.tunnels.AgentOnline(service.NodeID) {
		writeError(w, 503, "agent_offline", "Agent is offline")
		return
	}
	c, _ := r.Cookie(sessionCookie)
	sid, err := id.Token(24)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	handoff, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	cookie, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	now := time.Now()
	jar, err := newBoundedJar()
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if requestedPath == "" {
		requestedPath = a.resourceStartPath(service, rid)
	}
	idleTTL, absoluteTTL, _ := accessPolicyLimits(policy.Level)
	route, err := a.nodeGateway(r.Context(), user.WorkspaceID, service.NodeID)
	if err != nil {
		writeError(w, 503, "gateway_unavailable", "selected gateway unavailable")
		return
	}
	zone, origin := a.accessZone, ""
	if route != nil {
		zone, origin = route.Zone, route.Origin
	}
	s := &accessSession{routingNode: service.NodeID, gatewayOrigin: origin, id: sid, resourceID: rid, workspaceID: user.WorkspaceID, userID: user.ID, consoleHash: digest(c.Value), cookieHash: digest(cookie), cookieValue: cookie, handoffHash: digest(handoff), revision: profile.Revision, policyRevision: policy.Revision, policyLevel: policy.Level, idleTTL: idleTTL, expires: now.Add(absoluteTTL), handoffExpires: now.Add(accessHandoffTTL), lastUsed: now, activeCancel: map[string]context.CancelFunc{}, slots: make(chan struct{}, 8), revoked: make(chan struct{}), jar: jar, landingPath: requestedPath}
	s.transport = a.newAccessTransport(s)
	registered, reused, err := a.access.register(s, now, func() bool {
		return a.accessRates == nil || a.accessRates.allowSessionCreate(user.ID, a.clientIPs.Resolve(r), now)
	})
	if err != nil {
		if errors.Is(err, errAccessCreateRate) {
			writeError(w, 429, "access_create_rate", "web access session creation rate reached; retry shortly")
		} else {
			writeError(w, 429, "access_handoff_limit", "too many pending opens for this resource; retry shortly")
		}
		return
	}
	s = registered
	a.logger.Info("web access session issued", "user_id", user.ID, "workspace_id", user.WorkspaceID, "resource_id", rid, "access_session_id", s.id, "reused", reused)
	// Handoff code is returned in the authenticated JSON response and sent in a POST body only.
	// It is never included in a browser URL, log or referrer.
	writeJSON(w, 201, map[string]any{"session_id": s.id, "access_url": "https://" + accessHost(rid, zone) + "/", "expires_at": s.expires, "handoff_code": handoff, "handoff_path": "/__nd/bootstrap"})
}
func (a *API) deleteWebAccessSession(w http.ResponseWriter, r *http.Request) {
	if !a.access.revokeID(r.PathValue("id"), currentUser(r).ID) {
		writeError(w, 404, "not_found", "session not found")
		return
	}
	a.logger.Info("web access session revoked", "user_id", currentUser(r).ID, "access_session_id", r.PathValue("id"))
	w.WriteHeader(204)
}
func (a *API) serveAccess(w http.ResponseWriter, r *http.Request) {
	rid, ok := resourceFromHost(r.Host, a.accessZone)
	if !ok {
		http.Error(w, "unknown resource", 404)
		return
	}
	clientAddress := a.clientIPs.Resolve(r)
	reject := func(status int, reason, response string) {
		if a.logger != nil {
			a.logger.Info("web access denied", "resource_id", rid, "client_ip", clientAddress, "method", r.Method, "status", status, "reason", reason)
		}
		http.Error(w, response, status)
	}
	if a.accessRates != nil && !a.accessRates.allowRequest(clientAddress, time.Now()) {
		reject(http.StatusTooManyRequests, "request_rate", "request rate limit reached")
		return
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(5 * time.Minute))
	_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Minute))
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/__nd/bootstrap" {
		a.bootstrapAccess(w, r, rid)
		return
	}
	if r.URL.Path == "/__nd/wait" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		_, _ = io.WriteString(w, "<!doctype html><title>Noderivo</title><p>正在打开资源…</p>")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/__nd/") {
		http.NotFound(w, r)
		return
	}
	if _, err := r.Cookie(accessCookie); err != nil && a.redirectAccessLogin(w, r, rid) {
		return
	}
	upgrade := r.Header.Get("Upgrade")
	if r.Method == "CONNECT" || r.Method == "TRACE" || (upgrade != "" && !strings.EqualFold(upgrade, "websocket")) {
		reject(501, "unsupported_protocol", "unsupported protocol")
		return
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "same-origin" && !(site == "none" && r.Method == "GET") {
		reject(403, "fetch_site", "cross-origin request denied")
		return
	}
	origin := r.Header.Get("Origin")
	if origin != "" && origin != "https://"+accessHost(rid, a.accessZone) {
		reject(403, "origin", "origin denied")
		return
	}
	if (r.Method != http.MethodGet && r.Method != http.MethodHead || upgrade != "") && origin == "" {
		reject(403, "origin_missing", "origin required")
		return
	}
	c, err := r.Cookie(accessCookie)
	if err != nil {
		reject(401, "cookie_missing", "authentication required")
		return
	}
	lifetime := 5 * time.Minute
	if upgrade != "" {
		if r.Method != http.MethodGet || !connectionHeaderTokens(r.Header).Has("Upgrade") {
			reject(400, "invalid_upgrade", "invalid WebSocket upgrade")
			return
		}
		lifetime = time.Hour
	}
	if a.edge != nil {
		a.edge.serve(a, w, r, rid, c.Value, lifetime, upgrade != "")
		return
	}
	s, requestID, ctx, cancel, err := a.authorizeAccess(r.Context(), rid, c.Value, lifetime)
	if err != nil {
		if errors.Is(err, errAccessLimit) {
			reject(429, permitLimitReason(err), "too many concurrent requests")
			return
		}
		if errors.Is(err, errAccessCheckUnavailable) {
			reject(503, "authorization_unavailable", "authorization unavailable")
			return
		}
		if errors.Is(err, errAccessOffline) {
			reject(503, "agent_offline", "Agent is offline")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: accessCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		if a.redirectAccessLogin(w, r, rid) {
			return
		}
		reject(401, "session_or_permission", "access denied")
		return
	}
	defer func() { cancel(); a.finishAccess(s, requestID) }()
	if a.logger != nil {
		a.logger.Info("web access authorized", "user_id", s.userID, "workspace_id", s.workspaceID, "resource_id", rid, "access_session_id", s.id, "client_ip", clientAddress, "method", r.Method, "websocket", upgrade != "")
	}
	if upgrade != "" {
		a.proxyAccessWebSocket(w, r.WithContext(ctx), s)
		return
	}
	a.proxyAccess(w, r.WithContext(ctx), s)
}
func (a *API) bootstrapAccess(w http.ResponseWriter, r *http.Request, rid string) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	if a.accessRates != nil && !a.accessRates.allowHandoff(a.clientIPs.Resolve(r), time.Now()) {
		http.Error(w, "handoff rate limit reached", http.StatusTooManyRequests)
		return
	}
	if r.Header.Get("Origin") != a.consoleOrigin || (a.edge == nil && r.Header.Get("Sec-Fetch-Site") == "cross-site") {
		http.Error(w, "origin denied", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid handoff", 400)
		return
	}
	code := r.PostForm.Get("handoff_code")
	sid := r.PostForm.Get("session_id")
	if code == "" || sid == "" {
		http.Error(w, "invalid handoff", 401)
		return
	}
	if a.edge != nil {
		a.edge.bootstrap(w, r, rid, sid, code)
		return
	}
	s, cookieValue, landingPath, valid := a.access.consumeHandoff(sid, rid, code, time.Now())
	if !valid {
		http.Error(w, "invalid handoff", 401)
		return
	}
	// The console session is rechecked at bootstrap and on every proxied request.
	if _, err := a.validateAccess(r.Context(), s); err != nil {
		a.access.revokeID(s.id, s.userID)
		http.Error(w, "access denied", 401)
		return
	}
	writeBootstrap(w, cookieValue, landingPath, s.expires)
}
func writeBootstrap(w http.ResponseWriter, cookieValue, landingPath string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{Name: accessCookie, Value: cookieValue, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(time.Until(expires).Seconds())})
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, "<!doctype html><title>Noderivo</title><script>window.opener=null;location.replace("+strconv.Quote(landingPath)+")</script>")
}

// Deny the request without expiring an otherwise valid browser cookie
// when the database cannot complete an authorization check.
func interruptedCheck(err error) bool {
	if err == nil {
		return false
	}
	var db interface{ SQLState() string }
	var timeout net.Error
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &db) && db.SQLState() == "57014" || errors.As(err, &timeout) && timeout.Timeout()
}

func (a *API) validateAccess(ctx context.Context, s *accessSession) (domain.User, error) {
	if time.Now().After(s.expires) {
		return domain.User{}, errors.New("access session expired")
	}
	session, err := a.store.GetSession(ctx, s.consoleHash)
	if interruptedCheck(err) {
		return domain.User{}, errAccessCheckUnavailable
	}
	if err != nil || session.User.ID != s.userID || session.User.WorkspaceID != s.workspaceID || session.User.Status != "active" {
		return domain.User{}, errors.New("session revoked")
	}
	ws, err := a.webAccessStore()
	if err != nil {
		return domain.User{}, err
	}
	target, err := ws.GetWebAccessTarget(store.WithWorkspace(ctx, s.workspaceID), s.resourceID)
	if interruptedCheck(err) {
		return domain.User{}, errAccessCheckUnavailable
	}
	if err != nil || target.ProfileRevision != s.revision {
		return domain.User{}, errors.New("resource revoked")
	}
	policy := target.Policy
	if policy.ResourceID != s.resourceID || policy.WorkspaceID != s.workspaceID || policy.Revision != s.policyRevision || policy.Level != s.policyLevel || !accessPolicySatisfied(policy.Level, session, time.Now()) {
		return domain.User{}, errors.New("resource policy revoked")
	}
	service := target.Service
	if !a.tunnels.AgentOnline(service.NodeID) {
		return domain.User{}, errAccessOffline
	}
	route, err := a.gatewayForOrigin(s.workspaceID, target.GatewayOrigin)
	if err != nil || (route != nil && route.Origin != s.gatewayOrigin) {
		return domain.User{}, errors.New("gateway selection changed")
	}
	// A Service can keep its Resource ID while its runtime target changes.
	// Never reuse an idle connection to the previous container or endpoint.
	endpoint, err := a.relayEndpoint(service, s.resourceID)
	if err != nil {
		return domain.User{}, err
	}
	if err := a.access.refreshTarget(s, service, endpoint); err != nil {
		return domain.User{}, err
	}
	return session.User, nil
}

func (a *accessRegistry) refreshTarget(s *accessSession, service domain.Service, approved ...protocol.ServiceEndpoint) error {
	endpoint, err := relayEndpoint(service)
	if err != nil {
		return err
	}
	if len(approved) != 0 {
		endpoint = approved[0]
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions[s.id] != s {
		return errors.New("access session revoked")
	}
	if s.targetServiceID != "" && (s.targetServiceID != service.ID || s.targetNodeID != service.NodeID || s.targetEndpoint != endpoint) {
		for id := range s.grants {
			s.activeCancel[id]()
		}
		if s.transport != nil {
			s.transport.CloseIdleConnections()
		}
	}
	s.targetServiceID, s.targetNodeID, s.targetEndpoint = service.ID, service.NodeID, endpoint
	return nil
}

const (
	accessHTTPResponseHeaderTimeout = 40 * time.Second
	// The HTTP transport must be able to report a header timeout before the relay closes.
	accessHTTPRelayReadIdleTimeout = accessHTTPResponseHeaderTimeout + 5*time.Second
)

func (a *API) newAccessTransport(s *accessSession) *http.Transport {
	return newAccessHTTPTransport(func(ctx context.Context, _, _ string) (net.Conn, error) {
		select {
		case <-s.revoked:
			return nil, errors.New("access session revoked")
		default:
		}
		return a.dialResourceHTTP(ctx, domain.User{ID: s.userID, WorkspaceID: s.workspaceID}, s.resourceID, time.Now(), s.id, accessHTTPRelayReadIdleTimeout)
	})
}

func newAccessHTTPTransport(dial func(context.Context, string, string) (net.Conn, error)) *http.Transport {
	return &http.Transport{
		Proxy: nil, ForceAttemptHTTP2: false,
		MaxConnsPerHost: 6, MaxIdleConnsPerHost: 6, IdleConnTimeout: 10 * time.Second,
		MaxResponseHeaderBytes: 32 << 10, ResponseHeaderTimeout: accessHTTPResponseHeaderTimeout,
		DialContext: dial,
	}
}
func (a *API) authorizeAccess(parent context.Context, rid, cookieValue string, lifetime time.Duration) (*accessSession, string, context.Context, context.CancelFunc, error) {
	a.access.mu.Lock()
	var s *accessSession
	now := time.Now()
	hash := digest(cookieValue)
	for _, v := range a.access.sessions {
		if v.resourceID == rid && v.matchesCookie(hash) {
			s = v
			break
		}
	}
	if s == nil || now.After(s.expires) || now.Sub(s.lastUsed) > s.effectiveIdleTTL() || !s.bootstrapped {
		a.access.mu.Unlock()
		return nil, "", nil, nil, errors.New("invalid session")
	}
	if s.pending >= 32 {
		a.access.mu.Unlock()
		return nil, "", nil, nil, errAccessLimit
	}
	s.pending++
	a.access.mu.Unlock()
	wait, stopWait := context.WithTimeout(parent, 10*time.Second)
	defer stopWait()
	select {
	case s.slots <- struct{}{}:
	case <-s.revoked:
		a.access.mu.Lock()
		s.pending--
		a.access.mu.Unlock()
		return nil, "", nil, nil, errors.New("session revoked")
	case <-wait.Done():
		a.access.mu.Lock()
		s.pending--
		a.access.mu.Unlock()
		if parent.Err() != nil {
			return nil, "", nil, nil, parent.Err()
		}
		return nil, "", nil, nil, errAccessWaitTimeout
	}
	a.access.mu.Lock()
	s.pending--
	now = time.Now()
	if a.access.sessions[s.id] != s || now.After(s.expires) || now.Sub(s.lastUsed) > s.effectiveIdleTTL() || !s.bootstrapped {
		<-s.slots
		a.access.mu.Unlock()
		return nil, "", nil, nil, errors.New("invalid session")
	}
	s.active++
	s.lastUsed = now
	ctx, cancel := context.WithTimeout(parent, lifetime)
	requestID, tokenErr := id.Token(16)
	if tokenErr != nil {
		s.active--
		<-s.slots
		cancel()
		a.access.mu.Unlock()
		return nil, "", nil, nil, tokenErr
	}
	s.activeCancel[requestID] = cancel
	a.access.mu.Unlock()
	if _, err := a.validateAccess(ctx, s); err != nil {
		cancel()
		a.finishAccess(s, requestID)
		return nil, "", nil, nil, err
	}
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if a.access.idle(s) {
					cancel()
					return
				}
				c, cancelCheck := context.WithTimeout(ctx, 4*time.Second)
				_, err := a.validateAccess(c, s)
				cancelCheck()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return s, requestID, ctx, cancel, nil
}
func (a *API) finishAccess(s *accessSession, requestID string) {
	a.access.mu.Lock()
	defer a.access.mu.Unlock()
	if s.active > 0 {
		s.active--
		if s.slots != nil {
			<-s.slots
		}
	}
	delete(s.activeCancel, requestID)
	delete(s.grants, requestID)
}
func (a *API) logWebLimit(reason string, upgrade bool) {
	if a.logger != nil {
		a.logger.Info("web access denied", "status", http.StatusTooManyRequests, "reason", reason, "websocket", upgrade)
	}
}

func (a *API) proxyAccess(w http.ResponseWriter, r *http.Request, s *accessSession) {
	if r.ContentLength > 8<<20 {
		http.Error(w, "request too large", 413)
		return
	}
	if r.URL.IsAbs() || r.URL.Host != "" {
		http.Error(w, "invalid request target", 400)
		return
	}
	if a.edge == nil {
		if _, err := a.validateAccess(r.Context(), s); err != nil {
			http.Error(w, "access denied", 401)
			return
		}
	}
	target := &url.URL{Scheme: "http", Host: "localhost", Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	// Preserve a known upload length. Wrapping the body in MaxBytesReader
	// otherwise forces chunked encoding even on fixed-length uploads.
	req.ContentLength = r.ContentLength
	if r.ContentLength == 0 && (r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions) {
		req.Body = http.NoBody
	}
	requestHops := connectionHeaderTokens(r.Header)
	for key, vals := range r.Header {
		if !safeRequestHeader(key) || requestHops.Has(http.CanonicalHeaderKey(key)) {
			continue
		}
		for _, v := range vals {
			req.Header.Add(key, v)
		}
	}
	req.Host = "localhost"
	req.Header.Del("Cookie")
	client := &http.Client{Transport: s.transport, Jar: s.jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, serverTunnel.ErrOfficialQuota) {
			a.logWebLimit(webDialFailureReason(err), false)
			http.Error(w, "当前空间已达到官方网关会话额度", 429)
			return
		}
		if errors.Is(err, serverTunnel.ErrWebLimit) || errors.Is(err, serverTunnel.ErrWebRateLimit) {
			a.logWebLimit(webDialFailureReason(err), false)
			http.Error(w, "web transport busy", http.StatusTooManyRequests)
			return
		}
		if r.Context().Err() != nil {
			http.Error(w, "access ended", http.StatusUnauthorized)
			return
		}
		http.Error(w, "upstream unavailable", 502)
		return
	}
	defer resp.Body.Close()
	responseHops := connectionHeaderTokens(resp.Header)
	for key, vals := range resp.Header {
		if !safeResponseHeader(key) || responseHops.Has(http.CanonicalHeaderKey(key)) {
			continue
		}
		for _, v := range vals {
			w.Header().Add(key, v)
		}
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		u, e := url.Parse(loc)
		if e != nil {
			w.Header().Del("Location")
		} else if u.IsAbs() {
			if u.Scheme != "http" || !strings.EqualFold(u.Hostname(), "localhost") {
				w.Header().Del("Location")
			} else {
				w.Header().Set("Location", u.RequestURI())
			}
		}
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Content-Security-Policy", "worker-src 'none'")
	if resp.ContentLength > 64<<20 {
		http.Error(w, "response too large", http.StatusBadGateway)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	remaining := int64(64 << 20)
	for remaining > 0 {
		n, err := resp.Body.Read(buf[:min(int64(len(buf)), remaining)])
		if n > 0 {
			written, writeErr := w.Write(buf[:n])
			a.access.touch(s)
			remaining -= int64(written)
			if flusher != nil {
				flusher.Flush()
			}
			if writeErr != nil {
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
	// At the streaming ceiling, distinguish exact EOF from truncated data.
	if resp.ContentLength < 0 {
		if _, err := resp.Body.Read(buf[:1]); err != io.EOF {
			panic(http.ErrAbortHandler)
		}
	}
}
func safeRequestHeader(k string) bool {
	k = http.CanonicalHeaderKey(k)
	switch k {
	case "Host", "Cookie", "Proxy-Authorization", "Connection", "Upgrade", "Keep-Alive", "Transfer-Encoding", "Te", "Trailer", "Proxy-Connection", "Forwarded", "Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip":
		return false
	}
	return !strings.HasPrefix(k, "X-Noderivo-") && !strings.HasPrefix(k, "X-Forwarded-") && !strings.HasPrefix(k, "Proxy-")
}
func safeResponseHeader(k string) bool {
	k = http.CanonicalHeaderKey(k)
	switch k {
	case "Set-Cookie", "Connection", "Upgrade", "Keep-Alive", "Transfer-Encoding", "Te", "Trailer", "Proxy-Connection", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Content-Length":
		return false
	}
	return !strings.HasPrefix(k, "Access-Control-")
}

type headerNames map[string]struct{}

func (h headerNames) Has(name string) bool { _, ok := h[name]; return ok }

func connectionHeaderTokens(header http.Header) headerNames {
	names := make(headerNames)
	for _, value := range header.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if name := http.CanonicalHeaderKey(strings.TrimSpace(token)); name != "" {
				names[name] = struct{}{}
			}
		}
	}
	return names
}
