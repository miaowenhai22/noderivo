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
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

type browserEdge struct {
	permits                permitHub
	queueMu                sync.Mutex
	queues                 map[string]*permitQueue
	controller, relay, key string
	client                 *http.Client
}
type permitContextKey struct{}
type dialPermit struct {
	request  edgeRequest
	lifetime context.Context
}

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
	// Keep the Controller POST pool separate from WebSocket upgrades and
	// unrelated process-wide clients. Retire idle sockets before the peer
	// can be declared dead by the 12-second heartbeat deadline.
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     10 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	context.AfterFunc(ctx, transport.CloseIdleConnections)
	a.edge = &browserEdge{
		permits:    permitHub{root: ctx, access: a.access},
		controller: strings.TrimSuffix(controller, "/"), relay: relay, key: key,
		client: &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	go a.RunAccessCleanup(ctx)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.isAccessHost(r.Host) {
			a.serveAccess(w, r)
			return
		}
		fallback.ServeHTTP(w, r)
	}), nil
}
func (e *browserEdge) dialPermitChannel(ctx context.Context) (*websocket.Conn, error) {
	// A lost path can leave a half-open idle connection. Never reuse it
	// for a new grant or replay a failed dial POST.
	e.client.CloseIdleConnections()
	endpoint, _ := gateway.Endpoint(e.controller, "/api/v1/gateway/web/permit/v2")
	return gateway.Dial(ctx, endpoint, e.key)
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
	permit, ok := ctx.Value(permitContextKey{}).(dialPermit)
	if !ok {
		return nil, errors.New("no authorized request")
	}
	// Transport may detach dialing from the HTTP request to serve a later
	// waiter. Never keep using a released Controller grant for that dial.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(permit.lifetime, cancel)
	defer stop()
	if err := permit.lifetime.Err(); err != nil {
		return nil, err
	}
	grant := permit.request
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

// paceOfficialDials belongs to one session and target generation. Transport
// may start a second dial while a short request is about to return its
// connection. Give it a chance to do so before starting another audited dial.
// WebSockets use e.dial directly, and never wait behind HTTP traffic.
func (e *browserEdge) paceOfficialDials() func(context.Context, string, string) (net.Conn, error) {
	var mu sync.Mutex
	var last time.Time
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		permit, ok := ctx.Value(permitContextKey{}).(dialPermit)
		if !ok || permit.lifetime == nil {
			return nil, errors.New("no authorized request")
		}
		mu.Lock()
		recent := time.Since(last) < time.Second
		last = time.Now()
		mu.Unlock()
		if recent {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-permit.lifetime.Done():
				return nil, permit.lifetime.Err()
			case <-time.After(30 * time.Millisecond):
			}
		}
		return e.dial(ctx, network, addr)
	}
}

func (e *browserEdge) serve(a *API, w http.ResponseWriter, r *http.Request, rid, cookie string, lifetime time.Duration, upgrade bool) {
	if len(cookie) > 512 {
		http.Error(w, "invalid cookie", 401)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifetime)
	defer cancel()
	setup, stop := context.WithTimeout(ctx, 12*time.Second)
	defer stop()
	link := e.permits.connect(setup, e.dialPermitChannel)
	if link == nil {
		http.Error(w, "controller unavailable", 503)
		return
	}
	reply, id := e.authorize(setup, link, cancel, edgeRequest{Resource: rid, Cookie: cookie, Upgrade: upgrade})
	stop()
	defer func() { cancel(); link.release(id) }()
	if ctx.Err() != nil || link.ctx.Err() != nil || reply.Status < 200 || reply.Status > 599 {
		http.Error(w, "authorization unavailable", 503)
		return
	}
	if reply.Status != 200 {
		if reply.Status == http.StatusTooManyRequests {
			reason := reply.LimitReason
			switch reason {
			case "controller_stream_limit", "gateway_stream_limit", "gateway_queue_full", "session_queue_full", "session_wait_timeout":
			default:
				reason = "permit_limit"
			}
			a.logWebLimit(reason, upgrade)
		}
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
	if reply.Request == "" || reply.Target == "" || reply.Session == "" || !time.Now().Before(reply.Expires) {
		http.Error(w, "invalid permit", 503)
		return
	}
	cacheKey := reply.Session
	a.access.mu.Lock()
	if ctx.Err() != nil || link.ctx.Err() != nil {
		a.access.mu.Unlock()
		http.Error(w, "permit expired", 503)
		return
	}
	s := a.access.sessions[cacheKey]
	if s != nil && (s.link != link || s.resourceID != rid || s.generation != reply.Target) {
		a.access.revokeLocked(cacheKey, s)
		s = nil
	}
	if s == nil {
		jar, err := newBoundedJar()
		if err != nil {
			a.access.mu.Unlock()
			http.Error(w, "cookie store unavailable", 503)
			return
		}
		s = &accessSession{link: link, generation: reply.Target, activeCancel: make(map[string]context.CancelFunc), id: cacheKey, resourceID: rid, jar: jar, transport: newAccessHTTPTransport(e.dial), expires: reply.Expires, bootstrapped: true}
		if reply.Official {
			// Leave room for live WebSockets and other sessions within the default five.
			s.transport.DialContext = e.paceOfficialDials()
			s.transport.MaxConnsPerHost = 2
			s.transport.MaxIdleConnsPerHost = 2
		}
		a.access.sessions[cacheKey] = s
	}
	s.activeCancel[reply.Request] = cancel
	defer func() {
		a.access.mu.Lock()
		delete(s.activeCancel, reply.Request)
		stale := a.access.sessions[cacheKey] != s
		a.access.mu.Unlock()
		if stale {
			s.transport.CloseIdleConnections()
		}
	}()
	s.lastUsed = time.Now()
	a.access.mu.Unlock()
	request := edgeRequest{Session: reply.Session, Request: reply.Request, Upgrade: upgrade}
	if upgrade {
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-t.C:
					a.access.mu.Lock()
					touched := now.Sub(s.lastUsed) < 3*time.Second
					a.access.mu.Unlock()
					if touched && !link.send(permitFrame{ID: id, Op: "touch"}) {
						return
					}
				}
			}
		}()
	}
	r = r.WithContext(context.WithValue(ctx, permitContextKey{}, dialPermit{request, ctx}))
	if upgrade {
		a.proxyAccessWebSocket(w, r, s)
	} else {
		a.proxyAccess(w, r, s)
	}
}

// Bound outstanding authorization lookups per browser cookie below the
// Controller's 32 pending slots. Active grants remain Controller-limited.
type permitQueue struct {
	slots chan struct{}
	users int
}

func (e *browserEdge) authorize(ctx context.Context, link *permitLink, cancel context.CancelFunc, in edgeRequest) (edgeReply, uint64) {
	key := digest(in.Cookie)
	e.queueMu.Lock()
	if e.queues == nil {
		e.queues = make(map[string]*permitQueue)
	}
	q := e.queues[key]
	if q == nil {
		q = &permitQueue{slots: make(chan struct{}, 24)}
		e.queues[key] = q
	}
	if q.users >= 128 {
		e.queueMu.Unlock()
		return edgeReply{Status: 429, LimitReason: "gateway_queue_full"}, 0
	}
	q.users++
	e.queueMu.Unlock()
	defer func() {
		e.queueMu.Lock()
		q.users--
		if q.users == 0 {
			delete(e.queues, key)
		}
		e.queueMu.Unlock()
	}()
	select {
	case q.slots <- struct{}{}:
		defer func() { <-q.slots }()
		return link.acquire(ctx, cancel, in)
	case <-ctx.Done():
	case <-link.ctx.Done():
	}
	return edgeReply{Status: 503}, 0
}
