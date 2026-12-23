package httpapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	serverTunnel "github.com/miaonex/noderivo/server/internal/tunnel"
)

// WebSocket handshakes use the same approved Resource dial and per-request
// authorization as HTTP. Neither browser credentials nor a target URL cross
// the boundary; only application messages are relayed after both handshakes.
func (a *API) proxyAccessWebSocket(w http.ResponseWriter, r *http.Request, s *accessSession) {
	if r.URL.IsAbs() || r.URL.Host != "" {
		http.Error(w, "invalid request target", http.StatusBadRequest)
		return
	}
	var dial func(context.Context, string, string) (net.Conn, error)
	if a.edge != nil {
		dial = a.edge.dial
	} else {
		user, err := a.validateAccess(r.Context(), s)
		if err != nil {
			http.Error(w, "access denied", 401)
			return
		}
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return a.dialResourceHTTP(ctx, user, s.resourceID, time.Now(), s.id, 0)
		}
	}
	protocols := make([]string, 0, 4)
	for _, field := range r.Header.Values("Sec-Websocket-Protocol") {
		for _, value := range strings.Split(field, ",") {
			value = strings.TrimSpace(value)
			if value != "" {
				protocols = append(protocols, value)
			}
		}
	}
	if len(protocols) > 8 {
		http.Error(w, "too many WebSocket protocols", http.StatusBadRequest)
		return
	}
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, ForceAttemptHTTP2: false,
		MaxResponseHeaderBytes: 32 << 10, ResponseHeaderTimeout: 15 * time.Second,
		DialContext: dial}
	defer transport.CloseIdleConnections()
	target := (&url.URL{Scheme: "ws", Host: "localhost", Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}).String()
	upstream, response, err := websocket.Dial(r.Context(), target, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: transport, Jar: s.jar},
		HTTPHeader:   http.Header{"Origin": []string{"http://localhost"}},
		Subprotocols: protocols,
	})
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		if errors.Is(err, serverTunnel.ErrOfficialQuota) {
			a.logWebLimit(webDialFailureReason(err), true)
			http.Error(w, "当前空间已达到官方网关会话额度", 429)
			return
		}
		if errors.Is(err, serverTunnel.ErrWebLimit) || errors.Is(err, serverTunnel.ErrWebRateLimit) {
			a.logWebLimit(webDialFailureReason(err), true)
			http.Error(w, "web transport busy", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "upstream WebSocket unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.CloseNow()
	negotiated := upstream.Subprotocol()
	accepted := []string(nil)
	if negotiated != "" {
		accepted = []string{negotiated}
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Time{})
	_ = controller.SetWriteDeadline(time.Time{})
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: accepted})
	if err != nil {
		return
	}
	defer client.CloseNow()
	client.SetReadLimit(8 << 20)
	upstream.SetReadLimit(8 << 20)
	done := make(chan struct{}, 2)
	touch := func() { a.access.touch(s) }
	go func() { bridgeAccessMessages(r.Context(), client, upstream, touch); done <- struct{}{} }()
	go func() { bridgeAccessMessages(r.Context(), upstream, client, touch); done <- struct{}{} }()
	select {
	case <-done:
	case <-r.Context().Done():
	}
	_ = client.CloseNow()
	_ = upstream.CloseNow()
	<-done
}

func bridgeAccessMessages(ctx context.Context, from, to *websocket.Conn, touch func()) {
	var total int64
	for {
		messageCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		typ, reader, err := from.Reader(messageCtx)
		if err != nil {
			cancel()
			return
		}
		writer, err := to.Writer(messageCtx, typ)
		if err != nil {
			cancel()
			return
		}
		remaining := int64(64<<20) - total
		if remaining <= 0 {
			_ = writer.Close()
			cancel()
			return
		}
		n, err := io.Copy(writer, io.LimitReader(reader, remaining+1))
		total += n
		if n > 0 && touch != nil {
			touch()
		}
		closeErr := writer.Close()
		cancel()
		if err != nil || closeErr != nil || total > 64<<20 {
			return
		}
	}
}
