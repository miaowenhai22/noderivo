package tunnel

import (
	"context"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"github.com/miaonex/noderivo/internal/gateway"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

const webRelayIdleTimeout = 30 * time.Second

// WebDialInput is built only after the caller resolves and revalidates a scoped
// Resource HTTP Profile. Neither browser URLs nor request headers are dial inputs.
type WebDialInput struct {
	WorkspaceID                                              string
	Gateway                                                  *Gateway
	NodeID, ServiceID, ResourceID, UserID, AuditID, RelayURL string
	Endpoint                                                 protocol.ServiceEndpoint
	AuthenticatedAt                                          time.Time
	ReadIdleTimeout                                          time.Duration
}

type WebDialResult struct {
	Conn            net.Conn
	TunnelSessionID string
}

// DialClient joins the existing Manager session as an in-process client. The
// context controls establishment only; the returned Conn owns its lifecycle.
func (m *Manager) DialClient(ctx context.Context, in WebDialInput) (WebDialResult, error) {
	if in.NodeID == "" || in.ServiceID == "" || in.ResourceID == "" || in.UserID == "" || in.AuditID == "" || in.RelayURL == "" || in.AuthenticatedAt.IsZero() || in.Endpoint.Port < 1 || in.Endpoint.Port > 65535 || (in.Endpoint.Type != "tcp" && in.Endpoint.Type != "docker") || (in.Endpoint.Type == "tcp" && (net.ParseIP(in.Endpoint.Host) == nil || !net.ParseIP(in.Endpoint.Host).IsLoopback())) || (in.Endpoint.Type == "docker" && in.Endpoint.ContainerID == "") {
		return WebDialResult{}, errors.New("incomplete approved web tunnel target")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	op := "http"
	if in.ReadIdleTimeout == 0 {
		op = "websocket"
	}
	created, err := m.Create(CreateInput{Setup: dialCtx, Operation: op,
		WorkspaceID: in.WorkspaceID, Gateway: in.Gateway, NodeID: in.NodeID, ServiceID: in.ServiceID, ResourceID: in.ResourceID,
		AuditID: in.AuditID, UserID: in.UserID, RelayURL: in.RelayURL,
		Endpoint: in.Endpoint, AuthenticatedAt: in.AuthenticatedAt,
	})
	if err != nil {
		return WebDialResult{TunnelSessionID: created.SessionID}, err
	}
	var client net.Conn
	if in.Gateway == nil {
		local, other := net.Pipe()
		if _, err = m.Attach(created.SessionID, created.CLITicket, other); err != nil {
			local.Close()
			other.Close()
			m.Close(created.SessionID, "web_cancelled")
			return WebDialResult{TunnelSessionID: created.SessionID}, err
		}
		client = local
	} else {
		address, err := gateway.Endpoint(in.Gateway.Origin, gateway.RelayPath)
		if err != nil {
			m.Close(created.SessionID, "web_cancelled")
			return WebDialResult{TunnelSessionID: created.SessionID}, err
		}
		ws, err := gateway.Dial(dialCtx, address+"?session_id="+url.QueryEscape(created.SessionID), created.CLITicket)
		if err != nil {
			m.Close(created.SessionID, "web_cancelled")
			return WebDialResult{TunnelSessionID: created.SessionID}, err
		}
		client = websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	}
	readIdleTimeout := in.ReadIdleTimeout
	if readIdleTimeout <= 0 {
		readIdleTimeout = webRelayIdleTimeout
	}
	conn := &webClientConn{Conn: client, onClose: func(reason string) { m.Close(created.SessionID, reason) }, readIdleTimeout: readIdleTimeout}
	m.mu.Lock()
	session := m.sessions[created.SessionID]
	m.mu.Unlock()
	if session == nil {
		_ = conn.Close()
		return WebDialResult{TunnelSessionID: created.SessionID}, ErrSessionAbsent
	}
	select {
	case <-session.ready:
	case <-dialCtx.Done():
		m.Close(created.SessionID, "web_cancelled")
		_ = conn.Close()
		return WebDialResult{TunnelSessionID: created.SessionID}, dialCtx.Err()
	}
	m.mu.Lock()
	status, reason := session.Status, session.Reason
	m.mu.Unlock()
	if status != "CONNECTED" {
		_ = conn.Close()
		return WebDialResult{TunnelSessionID: created.SessionID}, fmt.Errorf("web tunnel %s: %s", status, reason)
	}
	conn.startIdleTimer()
	return WebDialResult{Conn: conn, TunnelSessionID: created.SessionID}, nil
}

// CloseResource is used when an HTTP Profile or managed Resource is revoked.
func (m *Manager) CloseResource(resourceID string) {
	m.closeWebSessions("", func(session *Session) bool { return session.ResourceID == resourceID })
}

// Reconfirming profiles after an ownership change invalidates Web transports
// in this workspace only. CLI access still follows membership and its grant.
func (m *Manager) CloseWorkspaceWeb(workspaceID string) {
	m.closeWebSessions(workspaceID, func(session *Session) bool { return session.WorkspaceID == workspaceID })
}
func (m *Manager) closeWebSessions(workspaceID string, matches func(*Session) bool) {
	m.mu.Lock()
	if workspaceID != "" {
		m.revokedWorkspaceWeb[workspaceID] = time.Now()
	}
	var sessions []*Session
	for _, session := range m.sessions {
		if session.Web && matches(session) && !terminal(session.Status) {
			sessions = append(sessions, session)
		}
	}
	m.mu.Unlock()
	for _, session := range sessions {
		m.finish(session, "CLOSED", "resource_revoked")
	}
}

type webClientConn struct {
	net.Conn
	onClose         func(string)
	once            sync.Once
	mu              sync.Mutex
	idleTimer       *time.Timer
	readIdleTimeout time.Duration
	closed          bool
}

// WebRelayConn enforces the same idle and write deadlines at an independent Gateway.
func WebRelayConn(conn net.Conn, readIdle time.Duration) net.Conn {
	if readIdle <= 0 {
		readIdle = webRelayIdleTimeout
	}
	c := &webClientConn{Conn: conn, readIdleTimeout: readIdle, onClose: func(string) { _ = conn.Close() }}
	c.startIdleTimer()
	return c
}

func (c *webClientConn) startIdleTimer() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.idleTimer = time.AfterFunc(c.readIdleTimeout, func() {
			c.onClose("web_idle")
			_ = c.Close()
		})
	}
}

func (c *webClientConn) touch() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && c.idleTimer != nil {
		c.idleTimer.Reset(c.readIdleTimeout)
	}
}

func (c *webClientConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.readIdleTimeout))
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.touch()
	}
	if isTimeout(err) {
		c.onClose("web_idle")
	}
	return n, err
}

func (c *webClientConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(webRelayIdleTimeout))
	n, err := c.Conn.Write(p)
	if n > 0 {
		// An HTTP upload can still be in progress when the response reader starts.
		if c.readIdleTimeout > webRelayIdleTimeout {
			_ = c.Conn.SetReadDeadline(time.Now().Add(c.readIdleTimeout))
		}
		c.touch()
	}
	if isTimeout(err) {
		c.onClose("web_idle")
	}
	return n, err
}

func (c *webClientConn) Close() error {
	var err error
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		if c.idleTimer != nil {
			c.idleTimer.Stop()
		}
		c.mu.Unlock()
		err = c.Conn.Close()
		c.onClose("client_closed")
	})
	return err
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
