package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

type browserEdge struct {
	controller, relay, key string
	client                 *http.Client
}
type permitContextKey struct{}

// NewBrowserGateway serves resource Origins on the gateway host. The fallback
// is exclusively the gateway's own control and relay API.
func NewBrowserGateway(ctx context.Context, controller, console, zone, relay, key string, fallback http.Handler) (http.Handler, error) {
	if _, err := gateway.Endpoint(controller, "/"); err != nil {
		return nil, err
	}
	if _, err := gateway.Endpoint(relay, "/"); err != nil {
		return nil, err
	}
	a := &API{logger: slog.Default(), access: newAccessRegistry(), accessRates: newAccessRateLimiter()}
	if err := a.SetAccessConfig(console, zone); err != nil || a.accessZone == "" {
		return nil, errors.New("invalid gateway Console origin or access zone")
	}
	a.edge = &browserEdge{strings.TrimSuffix(controller, "/"), relay, key, &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	go a.RunAccessCleanup(ctx)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.isAccessHost(r.Host) {
			a.serveAccess(w, r)
			return
		}
		fallback.ServeHTTP(w, r)
	}), nil
}
func (e *browserEdge) post(ctx context.Context, action string, in edgeRequest) (edgeReply, int) {
	var out edgeReply
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, "POST", e.controller+"/api/v1/gateway/web/"+action, bytes.NewReader(body))
	if err != nil {
		return out, 503
	}
	req.Header.Set("Authorization", "Bearer "+e.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return out, 503
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests && action == "dial" {
		// Legacy controllers return plain text only for official workspace quota.
		var failure edgeReply
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&failure) == nil {
			out.DialError = failure.DialError
		}
		return out, resp.StatusCode
	}
	if resp.StatusCode != 200 {
		return out, resp.StatusCode
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) != nil {
		return out, 503
	}
	return out, 200
}
func (e *browserEdge) bootstrap(w http.ResponseWriter, r *http.Request, rid, sid, code string) {
	out, status := e.post(r.Context(), "bootstrap", edgeRequest{Resource: rid, Session: sid, Handoff: code})
	if status != 200 {
		http.Error(w, "handoff denied", status)
		return
	}
	writeBootstrap(w, out.Cookie, out.Path, out.Expires)
}
func (e *browserEdge) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	grant, ok := ctx.Value(permitContextKey{}).(edgeRequest)
	if !ok {
		return nil, errors.New("no authorized request")
	}
	res, status := e.post(ctx, "dial", grant)
	if status == 429 {
		switch res.DialError {
		case "web_limit":
			return nil, tunnel.ErrWebLimit
		case "web_rate_limit":
			return nil, tunnel.ErrWebRateLimit
		}
		return nil, tunnel.ErrOfficialQuota
	}
	if status != 200 {
		return nil, errors.New("web dial denied")
	}
	addr, err := gateway.Endpoint(e.relay, gateway.RelayPath)
	if err != nil {
		return nil, err
	}
	c, err := gateway.Dial(ctx, addr+"?session_id="+url.QueryEscape(res.Session), res.Ticket)
	if err != nil {
		return nil, err
	}
	readIdle := accessHTTPRelayReadIdleTimeout
	if grant.Upgrade {
		readIdle = 0
	}
	return tunnel.WebRelayConn(websocket.NetConn(context.Background(), c, websocket.MessageBinary), readIdle), nil
}
func (e *browserEdge) serve(a *API, w http.ResponseWriter, r *http.Request, rid, cookie string, lifetime time.Duration, upgrade bool) {
	endpoint, _ := gateway.Endpoint(e.controller, "/api/v1/gateway/web/permit")
	ctx, cancel := context.WithTimeout(r.Context(), lifetime)
	defer cancel()
	setup, stop := context.WithTimeout(ctx, 12*time.Second)
	defer stop()
	c, err := gateway.Dial(setup, endpoint, e.key)
	if err != nil {
		http.Error(w, "controller unavailable", 503)
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(4096)
	var reply edgeReply
	if wsjson.Write(setup, c, edgeRequest{Resource: rid, Cookie: cookie, Upgrade: upgrade}) != nil || wsjson.Read(setup, c, &reply) != nil {
		http.Error(w, "authorization unavailable", 503)
		return
	}
	if reply.Status != 200 {
		if reply.Status == 401 {
			http.SetCookie(w, &http.Cookie{Name: accessCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
			if a.redirectAccessLogin(w, r, rid) {
				return
			}
		}
		http.Error(w, "access denied", reply.Status)
		return
	}
	// Every request is authorized independently. Reuse cookies and idle HTTP
	// connections only within the approved session and target generation.
	cacheKey := reply.Session + "." + reply.Target
	a.access.mu.Lock()
	s := a.access.sessions[cacheKey]
	if s == nil {
		jar, err := newBoundedJar()
		if err != nil {
			a.access.mu.Unlock()
			http.Error(w, "cookie store unavailable", 503)
			return
		}
		s = &accessSession{id: cacheKey, resourceID: rid, jar: jar, transport: newAccessHTTPTransport(e.dial), expires: reply.Expires, bootstrapped: true}
		a.access.sessions[cacheKey] = s
	}
	s.lastUsed = time.Now()
	a.access.mu.Unlock()
	request := edgeRequest{Session: reply.Session, Request: reply.Request, Upgrade: upgrade}
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				a.access.mu.Lock()
				touched := now.Sub(s.lastUsed) < 3*time.Second
				a.access.mu.Unlock()
				check, done := context.WithTimeout(ctx, 4*time.Second)
				var live bool
				err := wsjson.Write(check, c, touched)
				if err == nil {
					err = wsjson.Read(check, c, &live)
				}
				done()
				if err != nil || !live {
					return
				}
			}
		}
	}()
	r = r.WithContext(context.WithValue(ctx, permitContextKey{}, request))
	if upgrade {
		a.proxyAccessWebSocket(w, r, s)
	} else {
		a.proxyAccess(w, r, s)
	}
}
