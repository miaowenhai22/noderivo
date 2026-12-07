package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestResourceAccessHostBoundary(t *testing.T) {
	a := &API{access: newAccessRegistry()}
	if err := a.SetAccessConfig("https://localhost:8443", "access.localhost"); err != nil {
		t.Fatalf("isolated local HTTPS test origin rejected: %v", err)
	}
	if err := a.SetAccessConfig("https://nd.example.test", "r.nd.example.test"); err != nil {
		t.Fatal(err)
	}
	id := "12345678-1234-1234-1234-123456789abc"
	host := accessHost(id, a.accessZone)
	if got, ok := resourceFromHost(host, a.accessZone); !ok || got != id {
		t.Fatalf("host did not round trip: %q %v", got, ok)
	}
	for _, bad := range []string{"r-12345678123412341234123456789abc.evil.r.nd.example.test", "r-12345678123412341234123456789abc.r.nd.example.test.evil", "nd.example.test", "localhost"} {
		if _, ok := resourceFromHost(bad, a.accessZone); ok {
			t.Fatalf("accepted host %q", bad)
		}
	}
	for _, bad := range [][2]string{{"http://nd.example.test", "r.nd.example.test"}, {"https://nd.example.test:8443", "r.nd.example.test"}, {"https://nd.example.test", "*.r.nd.example.test"}, {"https://x.r.nd.example.test", "r.nd.example.test"}} {
		if err := a.SetAccessConfig(bad[0], bad[1]); err == nil {
			t.Fatalf("accepted config %q %q", bad[0], bad[1])
		}
	}
}
func TestAccessOriginAndCredentialGate(t *testing.T) {
	a := &API{access: newAccessRegistry()}
	if err := a.SetAccessConfig("https://nd.example.test", "r.nd.example.test"); err != nil {
		t.Fatal(err)
	}
	host := accessHost("12345678-1234-1234-1234-123456789abc", a.accessZone)
	cases := []struct {
		method, path, origin, site string
		want                       int
	}{
		{"GET", "/api/v1/auth/me", "", "same-origin", 401},
		{"GET", "/", "", "cross-site", 403},
		{"POST", "/__nd/bootstrap", "https://evil.example", "same-site", 403},
		{"GET", "/__nd/wait", "", "", 200},
		{"GET", "/", "", "same-origin", 401},
		{"GET", "/", "", "", 403},
		{"POST", "/api", "", "same-site", 403},
		{"POST", "/api", "https://nd.example.test", "same-site", 403},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, "https://"+host+tc.path, nil)
		r.Host = host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		w := httptest.NewRecorder()
		a.serveAccess(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
	r := httptest.NewRequest("GET", "https://evil.r.nd.example.test/", nil)
	r.Host = "evil.r.nd.example.test"
	w := httptest.NewRecorder()
	a.serveAccess(w, r)
	if w.Code != 404 {
		t.Fatalf("unknown host: %d", w.Code)
	}
}

func TestAccessWebSocketUpgradeUsesHTTPHeaders(t *testing.T) {
	a := &API{access: newAccessRegistry()}
	if err := a.SetAccessConfig("https://nd.example.test", "r.nd.example.test"); err != nil {
		t.Fatal(err)
	}
	host := accessHost("12345678-1234-1234-1234-123456789abc", a.accessZone)
	for _, tc := range []struct {
		name, upgrade, origin string
		connection            []string
		wantStatus            int
		wantBody              string
	}{
		{"query only", "", "", nil, 401, "access denied"},
		{"WebSocket requires origin", "websocket", "", []string{"Upgrade"}, 403, "origin required"},
		{"reject partial token", "websocket", "https://" + host, []string{"not-upgrade"}, 400, "invalid WebSocket upgrade"},
		{"valid handshake still checks authorization", "WebSocket", "https://" + host, []string{"keep-alive", "uPgRaDe"}, 401, "access denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+host+"/arbitrary?transport=websocket", nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Upgrade", tc.upgrade)
			for _, value := range tc.connection {
				req.Header.Add("Connection", value)
			}
			req.AddCookie(&http.Cookie{Name: accessCookie, Value: "unrecognized"})
			w := httptest.NewRecorder()
			a.serveAccess(w, req)
			if w.Code != tc.wantStatus || strings.TrimSpace(w.Body.String()) != tc.wantBody {
				t.Fatalf("response = %d %q, want %d %q", w.Code, w.Body.String(), tc.wantStatus, tc.wantBody)
			}
		})
	}
}

func TestBookmarkNavigationRequiresLoginWithoutMakingURLCredential(t *testing.T) {
	a := &API{access: newAccessRegistry()}
	if err := a.SetAccessConfig("https://nd.example.test", "r.nd.example.test"); err != nil {
		t.Fatal(err)
	}
	rid := "12345678-1234-1234-1234-123456789abc"
	host := accessHost(rid, a.accessZone)
	for _, tc := range []struct {
		path, mode, dest string
		status           int
	}{
		{"/grafana/d/abc?view=1", "navigate", "document", http.StatusSeeOther},
		{"/grafana/app.js", "no-cors", "script", http.StatusUnauthorized},
		{"//evil.example/path", "navigate", "document", http.StatusUnauthorized},
		{"/%5c%5cevil.example", "navigate", "document", http.StatusUnauthorized},
	} {
		r := httptest.NewRequest("GET", "https://"+host+tc.path, nil)
		r.Host = host
		r.Header.Set("Sec-Fetch-Mode", tc.mode)
		r.Header.Set("Sec-Fetch-Dest", tc.dest)
		r.Header.Set("Sec-Fetch-Site", "none")
		w := httptest.NewRecorder()
		a.serveAccess(w, r)
		if w.Code != tc.status {
			t.Fatalf("%q: status %d, want %d", tc.path, w.Code, tc.status)
		}
		if tc.status == http.StatusSeeOther {
			location := w.Header().Get("Location")
			if !strings.HasPrefix(location, a.consoleOrigin+"/#/open/"+rid+"?") || !strings.Contains(location, "path=") || strings.Contains(location, "handoff") {
				t.Fatalf("unsafe bookmark redirect: %q", location)
			}
		}
	}
	for _, path := range []string{"/safe?q=1", "/"} {
		if got, ok := accessReturnPath(path); !ok || got != path {
			t.Fatalf("rejected %q: %q", path, got)
		}
	}
	for _, path := range []string{"https://evil.example/", "//evil.example/", "/__nd/bootstrap", "/%5c%5cevil.example", "/x\nLocation:evil"} {
		if _, ok := accessReturnPath(path); ok {
			t.Fatalf("accepted unsafe path %q", path)
		}
	}
	r := httptest.NewRequest("GET", "https://"+host+"/grafana/d/abc", nil)
	r.Host = host
	r.AddCookie(&http.Cookie{Name: accessCookie, Value: "expired-cookie"})
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("Sec-Fetch-Site", "none")
	w := httptest.NewRecorder()
	a.serveAccess(w, r)
	response := w.Result()
	defer response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || !strings.Contains(response.Header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("expired cookie did not restart login: %d %q", response.StatusCode, response.Header.Get("Set-Cookie"))
	}
}

func TestPublicAccessRateLimits(t *testing.T) {
	l := newAccessRateLimiter()
	now := time.Now()
	for i := 0; i < 600; i++ {
		if !l.allowRequest("203.0.113.7", now) {
			t.Fatalf("request %d was rejected before the limit", i)
		}
	}
	if l.allowRequest("203.0.113.7", now) || !l.allowRequest("203.0.113.8", now) {
		t.Fatal("per-client request limit was not enforced")
	}
	for i := 0; i < 120; i++ {
		if !l.allowHandoff("203.0.113.7", now) {
			t.Fatalf("handoff %d was rejected before the limit", i)
		}
	}
	if l.allowHandoff("203.0.113.7", now) || !l.allowHandoff("203.0.113.7", now.Add(time.Minute)) {
		t.Fatal("handoff limit or reset failed")
	}
}

func TestAccessHandoffRejectsExpiryReplayAndResourceSwap(t *testing.T) {
	a := &API{access: newAccessRegistry(), consoleOrigin: "https://nd.example.test"}
	rid := "12345678-1234-1234-1234-123456789abc"
	for _, tc := range []struct {
		name, resourceID, hash string
		expires                time.Time
	}{
		{"expired", rid, digest("one-time-code"), time.Now().Add(-time.Second)},
		{"replay", rid, "", time.Now().Add(time.Minute)},
		{"resource-swap", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", digest("one-time-code"), time.Now().Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.access.sessions["session"] = &accessSession{id: "session", resourceID: tc.resourceID, handoffHash: tc.hash, handoffExpires: tc.expires}
			r := httptest.NewRequest(http.MethodPost, "https://resource.example/__nd/bootstrap", strings.NewReader("session_id=session&handoff_code=one-time-code"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", a.consoleOrigin)
			w := httptest.NewRecorder()
			a.bootstrapAccess(w, r, rid)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("handoff accepted: %d", w.Code)
			}
		})
	}
}
func TestAccessRevocationCancelsActiveRequests(t *testing.T) {
	reg := newAccessRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	reg.sessions["id"] = &accessSession{id: "id", userID: "user", resourceID: "resource", activeCancel: map[string]context.CancelFunc{"request": cancel}, expires: time.Now().Add(time.Minute)}
	if !reg.revokeID("id", "user") {
		t.Fatal("revocation failed")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("active request was not cancelled")
	}
	if reg.revokeID("id", "user") {
		t.Fatal("replay revocation succeeded")
	}
	if safeRequestHeader("X-Forwarded-For") || safeRequestHeader("Cookie") || safeResponseHeader("Set-Cookie") {
		t.Fatal("sensitive headers passed filter")
	}
	if !connectionHeaderTokens(http.Header{"Connection": []string{"keep-alive, X-Private"}}).Has("X-Private") {
		t.Fatal("Connection nominated header was not removed")
	}
}

func TestAccessSessionReuseIsolationAndExpiry(t *testing.T) {
	now := time.Now()
	reg := newAccessRegistry()
	newSession := func(id, resource, user, console, workspace string, revision int64) *accessSession {
		return &accessSession{id: id, resourceID: resource, userID: user, consoleHash: console, workspaceID: workspace,
			revision: revision, handoffHash: digest(id), handoffExpires: now.Add(accessHandoffTTL),
			cookieValue: "cookie-" + id, cookieHash: digest("cookie-" + id),
			expires: now.Add(accessAbsoluteTTL), lastUsed: now, revoked: make(chan struct{}),
			activeCancel: map[string]context.CancelFunc{}, landingPath: "/"}
	}
	first, reused, err := reg.register(newSession("open-0", "nacos", "user", "login", "workspace", 1), now, nil)
	if err != nil || reused {
		t.Fatalf("first registration: reused=%v err=%v", reused, err)
	}
	if _, cookie, _, ok := reg.consumeHandoff(first.id, "nacos", "open-0", now); !ok || cookie != "cookie-open-0" {
		t.Fatal("initial handoff failed")
	}
	for i := 1; i < 30; i++ {
		code := fmt.Sprintf("open-%d", i)
		got, wasReused, err := reg.register(newSession(code, "nacos", "user", "login", "workspace", 1), now, func() bool { t.Fatal("reuse charged new-session rate"); return false })
		if err != nil || !wasReused || got != first {
			t.Fatalf("open %d: reused=%v err=%v", i, wasReused, err)
		}
		if _, _, _, ok := reg.consumeHandoff(first.id, "nacos", code, now); !ok {
			t.Fatalf("handoff %d failed", i)
		}
	}
	if len(reg.sessions) != 1 || !first.matchesCookie(digest("cookie-open-29")) {
		t.Fatal("30 opens did not reuse one valid session")
	}
	if _, _, _, ok := reg.consumeHandoff(first.id, "nacos", "open-29", now); ok {
		t.Fatal("handoff replay succeeded")
	}
	for i := 0; i < 20; i++ {
		_, wasReused, err := reg.register(newSession(fmt.Sprintf("other-%d", i), fmt.Sprintf("resource-%d", i), "user", "login", "workspace", 1), now, nil)
		if err != nil || wasReused {
			t.Fatalf("distinct Resource %d denied: %v", i, err)
		}
	}
	if len(reg.sessions) != 21 {
		t.Fatalf("20 distinct Resources lost: %d sessions", len(reg.sessions))
	}
	for i, variant := range []struct {
		user, console, workspace string
		revision                 int64
	}{
		{"other-user", "login", "workspace", 1}, {"user", "other-login", "workspace", 1},
		{"user", "login", "other-workspace", 1}, {"user", "login", "workspace", 2},
	} {
		_, wasReused, err := reg.register(newSession(fmt.Sprintf("isolated-%d", i), "nacos", variant.user, variant.console, variant.workspace, variant.revision), now, nil)
		if err != nil || wasReused {
			t.Fatalf("security context %d reused: %v", i, err)
		}
	}
	reg.prune(now.Add(accessIdleTTL + time.Second))
	if len(reg.sessions) != 0 {
		t.Fatalf("idle sessions remain: %d", len(reg.sessions))
	}
}

func TestConcurrentOpenSharesPendingSessionAndRevokes(t *testing.T) {
	now := time.Now()
	reg := newAccessRegistry()
	const n = 30
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code := fmt.Sprintf("parallel-%d", i)
			_, _, err := reg.register(&accessSession{id: code, resourceID: "nacos", userID: "user", workspaceID: "workspace", consoleHash: "login", revision: 1,
				handoffHash: digest(code), cookieHash: digest("cookie-" + code), cookieValue: "cookie-" + code,
				handoffExpires: now.Add(accessHandoffTTL), expires: now.Add(accessAbsoluteTTL), lastUsed: now,
				revoked: make(chan struct{}), activeCancel: map[string]context.CancelFunc{}}, now, nil)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(reg.sessions) != 1 {
		t.Fatalf("concurrent opens created %d sessions", len(reg.sessions))
	}
	var s *accessSession
	for _, value := range reg.sessions {
		s = value
	}
	for i := 0; i < n; i++ {
		if _, _, _, ok := reg.consumeHandoff(s.id, "nacos", fmt.Sprintf("parallel-%d", i), now); !ok {
			t.Fatalf("concurrent handoff %d failed", i)
		}
	}
	if !s.bootstrapped {
		t.Fatal("session was not activated")
	}
	if _, _, _, ok := reg.consumeHandoff(s.id, "nacos", "parallel-0", now); ok {
		t.Fatal("replay accepted")
	}
	if !reg.revokeID(s.id, "user") || len(reg.sessions) != 0 {
		t.Fatal("revocation failed")
	}
}

func TestExpiredInitialHandoffClearsSecretButKeepsValidConcurrentOpen(t *testing.T) {
	now := time.Now()
	reg := newAccessRegistry()
	first := &accessSession{id: "first", resourceID: "nacos", userID: "user", workspaceID: "workspace", consoleHash: "login", revision: 1,
		handoffHash: digest("first-code"), handoffExpires: now.Add(accessHandoffTTL),
		cookieHash: digest("first-cookie"), cookieValue: "first-cookie",
		expires: now.Add(accessAbsoluteTTL), lastUsed: now, revoked: make(chan struct{}), activeCancel: map[string]context.CancelFunc{}}
	if _, reused, err := reg.register(first, now, nil); err != nil || reused {
		t.Fatalf("first: %v %v", reused, err)
	}
	secondTime := now.Add(20 * time.Second)
	second := &accessSession{id: "second", resourceID: "nacos", userID: "user", workspaceID: "workspace", consoleHash: "login", revision: 1,
		handoffHash: digest("second-code"), handoffExpires: secondTime.Add(accessHandoffTTL),
		cookieHash: digest("second-cookie"), cookieValue: "second-cookie",
		expires: secondTime.Add(accessAbsoluteTTL), lastUsed: secondTime, revoked: make(chan struct{}), activeCancel: map[string]context.CancelFunc{}}
	if got, reused, err := reg.register(second, secondTime, nil); err != nil || !reused || got != first {
		t.Fatalf("concurrent reuse: %v %v", reused, err)
	}
	reg.prune(now.Add(31 * time.Second))
	if first.handoffHash != "" || first.cookieValue != "" || len(reg.sessions) != 1 {
		t.Fatal("expired initial handoff retained its secret or revoked the valid open")
	}
	if _, _, _, ok := reg.consumeHandoff(first.id, "nacos", "first-code", now.Add(31*time.Second)); ok {
		t.Fatal("expired initial handoff succeeded")
	}
	if _, cookie, _, ok := reg.consumeHandoff(first.id, "nacos", "second-code", now.Add(31*time.Second)); !ok || cookie != "second-cookie" {
		t.Fatal("valid concurrent handoff failed")
	}
}

func TestAccessSessionCreationRateIsIndependent(t *testing.T) {
	l := newAccessRateLimiter()
	now := time.Now()
	for i := 0; i < 60; i++ {
		if !l.allowSessionCreate("user", "203.0.113.7", now) {
			t.Fatalf("create %d denied", i)
		}
	}
	if l.allowSessionCreate("user", "203.0.113.7", now) {
		t.Fatal("unbounded creation allowed")
	}
	if !l.allowSessionCreate("user", "203.0.113.7", now.Add(time.Minute)) {
		t.Fatal("creation rate did not reset")
	}
}

func TestActiveAccessSurvivesCleanupUntilIdle(t *testing.T) {
	now := time.Now()
	reg := newAccessRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &accessSession{id: "active", userID: "user", resourceID: "nacos", bootstrapped: true,
		expires: now.Add(accessAbsoluteTTL), lastUsed: now, revoked: make(chan struct{}),
		activeCancel: map[string]context.CancelFunc{"websocket": cancel}}
	reg.sessions[s.id] = s
	reg.touch(s) // WebSocket traffic and streamed HTTP writes refresh activity.
	reg.prune(now.Add(10 * time.Minute))
	select {
	case <-ctx.Done():
		t.Fatal("active access was interrupted before idle expiry")
	default:
	}
	reg.prune(now.Add(accessIdleTTL + time.Minute))
	select {
	case <-ctx.Done():
	default:
		t.Fatal("idle access was not cancelled")
	}
}

func TestQueuedAccessWakesOnRevocationAndIsBounded(t *testing.T) {
	rid := "12345678-1234-1234-1234-123456789abc"
	reg := newAccessRegistry()
	s := &accessSession{id: "session", userID: "user", resourceID: rid, cookieHash: digest("browser-cookie"), bootstrapped: true,
		expires: time.Now().Add(time.Hour), lastUsed: time.Now(), slots: make(chan struct{}, 8), revoked: make(chan struct{}), activeCancel: map[string]context.CancelFunc{}}
	reg.sessions[s.id] = s
	for i := 0; i < cap(s.slots); i++ {
		s.slots <- struct{}{}
	}
	a := &API{access: reg}
	done := make(chan error, 1)
	go func() {
		_, _, _, _, err := a.authorizeAccess(context.Background(), rid, "browser-cookie", time.Minute)
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		reg.mu.Lock()
		pending := s.pending
		reg.mu.Unlock()
		if pending == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("request did not queue")
		}
		time.Sleep(time.Millisecond)
	}
	reg.mu.Lock()
	s.pending = 32
	reg.mu.Unlock()
	if _, _, _, _, err := a.authorizeAccess(context.Background(), rid, "browser-cookie", time.Minute); !errors.Is(err, errAccessLimit) {
		t.Fatalf("queue capacity was not enforced: %v", err)
	}
	if !reg.revokeID(s.id, s.userID) {
		t.Fatal("revoke failed")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("queued request survived revocation")
		}
	case <-time.After(time.Second):
		t.Fatal("queued request did not wake on revocation")
	}
}

func TestAccessCookieJarIsBoundedAndSupportsSecureUpstreamCookies(t *testing.T) {
	jar, err := newBoundedJar()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("http://localhost/")
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "secret", Secure: true, Path: "/"}})
	got := jar.Cookies(u)
	if len(got) != 1 || got[0].Value != "secret" {
		t.Fatalf("secure upstream cookie missing: %#v", got)
	}
	for i := 0; i < 40; i++ {
		jar.SetCookies(u, []*http.Cookie{{Name: fmt.Sprintf("cookie-%d", i), Value: "x", Path: "/"}})
	}
	if len(jar.Cookies(u)) > 32 {
		t.Fatal("cookie cap exceeded")
	}
	jar.SetCookies(u, []*http.Cookie{{Name: "too-big", Value: strings.Repeat("x", 4097), Path: "/"}})
	for _, c := range jar.Cookies(u) {
		if c.Name == "too-big" {
			t.Fatal("oversized cookie accepted")
		}
	}
}

func TestAccessHTTPTransportReusesConnectionAndRevocationClosesIdle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	var dials atomic.Int32
	s := &accessSession{id: "session", userID: "user", revoked: make(chan struct{}), activeCancel: map[string]context.CancelFunc{}}
	s.transport = newAccessHTTPTransport(func(ctx context.Context, _, _ string) (net.Conn, error) {
		select {
		case <-s.revoked:
			return nil, errors.New("revoked")
		default:
		}
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(upstream.URL, "http://"))
	})
	reg := newAccessRegistry()
	reg.sessions[s.id] = s
	oldContainer := strings.Repeat("a", 64)
	service := domain.Service{ID: "service", NodeID: "node", Type: "tcp", RuntimeType: "docker", RuntimeRef: &oldContainer, EndpointType: "docker", EndpointPort: 3000}
	if err := reg.refreshTarget(s, service); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: s.transport}
	for i := 0; i < 160; i++ {
		resp, err := client.Get("http://localhost/")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(body) != "ok" {
			t.Fatalf("request %d: body=%q err=%v", i, body, err)
		}
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("160 HTTP requests used %d upstream connections", got)
	}
	newContainer := strings.Repeat("b", 64)
	service.RuntimeRef = &newContainer
	if err := reg.refreshTarget(s, service); err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get("http://localhost/")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if got := dials.Load(); got != 2 {
		t.Fatalf("new container reused old upstream connection: dials=%d", got)
	}
	if !reg.revokeID(s.id, s.userID) {
		t.Fatal("session revocation failed")
	}
	if resp, err := client.Get("http://localhost/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("revoked session reused an idle upstream connection")
	}
}

func TestAccessWebSocketMessageBridge(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		typ, message, err := conn.Read(r.Context())
		if err == nil {
			_ = conn.Write(r.Context(), typ, message)
		}
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			t.Errorf("upstream dial: %v", err)
			return
		}
		defer up.CloseNow()
		client, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer client.CloseNow()
		done := make(chan struct{}, 2)
		go func() { bridgeAccessMessages(r.Context(), client, up, nil); done <- struct{}{} }()
		go func() { bridgeAccessMessages(r.Context(), up, client, nil); done <- struct{}{} }()
		<-done
		_ = up.CloseNow()
		_ = client.CloseNow()
		<-done
	}))
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()
	if err := client.Write(ctx, websocket.MessageText, []byte("hello through gateway")); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := client.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(payload) != "hello through gateway" {
		t.Fatalf("WebSocket bridge response: %q %v %v", payload, typ, err)
	}
}
