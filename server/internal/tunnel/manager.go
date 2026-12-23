package tunnel

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/id"
)

var (
	ErrAgentOffline  = errors.New("agent is offline")
	ErrSessionAbsent = errors.New("tunnel session not found")
	ErrTicket        = errors.New("invalid or expired tunnel ticket")
	ErrUserRevoked   = errors.New("user authorization was revoked")
	ErrOfficialQuota = errors.New("official gateway workspace quota reached")
	ErrWebLimit      = errors.New("web transport connection limit reached")
	ErrWebRateLimit  = errors.New("web transport connection rate limit reached")
)

// HTTP/1.1 web requests currently open one Tunnel Session per upstream
// connection. A Grafana page load can exceed 120 short connections in a
// rolling minute, so keep a bounded burst allowance while retaining the
// independent active-connection limits below.
const (
	webGlobalStartsPerMinute = 1200
	webUserStartsPerMinute   = 300
	// A browser can hold several HTTP/1.1 connections per Resource Origin.
	// Four open management pages exhausted the former eight-connection user
	// allowance even though each Resource remained within its own limit.
	webUserActiveLimit = 32
)

type Hooks struct {
	Connected    func(auditID, tokenID, sessionID string)
	Finalized    func(auditID, status, reason, sessionID string, bytesUp, bytesDown int64)
	WebConnected func(auditID, sessionID string) error
	WebFinalized func(auditID, status, reason, sessionID string, bytesUp, bytesDown int64)
}

type Manager struct {
	gatewayActive       map[string]int
	changes             []RouteChange
	GatewayLimit        func(Gateway) int // installed before serving
	officialConcurrent  int
	officialActive      map[string]int
	admitHour           func(string) (bool, error)
	mu                  sync.Mutex
	agents              map[string]*agentControl
	sessions            map[string]*Session
	requests            map[string]chan protocol.ControlMessage
	revokedMembership   map[[2]string]time.Time
	revokedWorkspaceWeb map[string]time.Time
	revokedAt           map[string]time.Time
	revokedTokens       map[string]time.Time
	revokedServices     map[string]time.Time
	revokedConsoles     map[string]time.Time
	ticketTTL           time.Duration
	hooks               Hooks
	webActive           int
	webUsers            map[string]int
	webResources        map[string]int
	webStarted          []time.Time
	webUserStarted      map[string][]time.Time
}

type agentControl struct {
	selection SelectionInfo
	choice    string
	fin       bool
	since     time.Time
	send      func(protocol.ControlMessage) error
	close     func()
}

type Session struct {
	WorkspaceID string
	ID          string
	NodeID      string
	ServiceID   string
	AuditID     string
	TokenID     string
	UserID      string
	ResourceID  string
	GrantID     string
	ConsoleHash string
	Web         bool
	Status      string
	Reason      string
	CreatedAt   time.Time
	ExpiresAt   time.Time
	ConnectedAt time.Time
	ClosedAt    time.Time

	official                      bool
	external                      bool
	remote                        *websocket.Conn
	secondary                     *websocket.Conn
	connectedSides                int
	ingressID, agentID, operation string
	owner                         *agentControl
	cliTicket                     [32]byte
	agentTicket                   [32]byte
	cliUsed                       bool
	agentUsed                     bool
	cliConn                       net.Conn
	agentConn                     net.Conn
	timer                         *time.Timer
	done                          chan struct{}
	ready                         chan struct{}
	readyOnce                     sync.Once
	relayDone                     chan struct{}
	relayDoneOnce                 sync.Once
	finishOnce                    sync.Once
	lifeTimer                     *time.Timer
	grantUntil                    time.Time
	bytesUp                       atomic.Int64
	bytesDown                     atomic.Int64
}

type CreateInput struct {
	Ingress                                               *Gateway
	Operation                                             string
	StreamFIN                                             bool
	AgentChoice                                           string
	WorkspaceID                                           string
	Gateway                                               *Gateway
	NodeID, ServiceID, AuditID, TokenID, UserID, RelayURL string
	Endpoint                                              protocol.ServiceEndpoint
	AuthenticatedAt                                       time.Time
	ResourceID                                            string // nonempty only for the internal web transport
	GrantID, ConsoleHash                                  string
	GrantUntil                                            time.Time
	Setup                                                 context.Context
}

type CreateResult struct {
	StreamFIN bool
	SessionID string
	CLITicket string
	ExpiresAt time.Time
}

type Status struct {
	ID          string    `json:"session_id"`
	Status      string    `json:"status"`
	CloseReason string    `json:"close_reason,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func NewManager(ticketTTL time.Duration, hooks Hooks) *Manager {
	return &Manager{gatewayActive: map[string]int{}, officialActive: make(map[string]int), agents: make(map[string]*agentControl), sessions: make(map[string]*Session), requests: make(map[string]chan protocol.ControlMessage), revokedWorkspaceWeb: make(map[string]time.Time), revokedMembership: make(map[[2]string]time.Time), revokedAt: make(map[string]time.Time), revokedTokens: make(map[string]time.Time), revokedServices: make(map[string]time.Time), revokedConsoles: make(map[string]time.Time), ticketTTL: ticketTTL, hooks: hooks, webUsers: make(map[string]int), webResources: make(map[string]int), webUserStarted: make(map[string][]time.Time)}
}

func (m *Manager) RegisterAgent(nodeID string, send func(protocol.ControlMessage) error, closeControl func()) func() {
	return m.RegisterRoute(nodeID, "", false, send, closeControl)
}
func (m *Manager) AgentChoice(node string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.agents[node]; a != nil {
		return a.choice
	}
	return ""
}
func (m *Manager) RegisterRoute(nodeID, choice string, fin bool, send func(protocol.ControlMessage) error, closeControl func()) func() {
	return m.RegisterSelectedRoute(nodeID, choice, SelectionInfo{}, fin, send, closeControl)
}
func (m *Manager) RegisterSelectedRoute(nodeID, choice string, info SelectionInfo, fin bool, send func(protocol.ControlMessage) error, closeControl func()) func() {
	control := &agentControl{choice: choice, selection: info, fin: fin, since: time.Now().UTC(), send: send, close: closeControl}
	m.mu.Lock()
	previous := m.agents[nodeID]
	m.agents[nodeID] = control
	if choice != "" {
		if len(m.changes) >= 256 {
			copy(m.changes, m.changes[1:])
			m.changes = m.changes[:255]
		}
		m.changes = append(m.changes, RouteChange{nodeID, choice, control.since, info})
	}
	m.mu.Unlock()
	if previous != nil {
		previous.close()
	}
	return func() {
		m.mu.Lock()
		if m.agents[nodeID] == control {
			delete(m.agents, nodeID)
		}
		type affectedSession struct {
			session *Session
			status  string
		}
		var affected []affectedSession
		for _, session := range m.sessions {
			if session.owner == control && !terminal(session.Status) {
				status := "FAILED"
				if session.Status == "CONNECTED" {
					status = "CLOSED"
				}
				affected = append(affected, affectedSession{session: session, status: status})
			}
		}
		m.mu.Unlock()
		for _, affected := range affected {
			m.finish(affected.session, affected.status, "agent_offline")
		}
	}
}

func (m *Manager) AgentOnline(nodeID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.agents[nodeID] != nil
}

func (m *Manager) UpgradeAgent(nodeID, targetVersion string) error {
	m.mu.Lock()
	control := m.agents[nodeID]
	m.mu.Unlock()
	if control == nil {
		return ErrAgentOffline
	}
	return control.send(protocol.ControlMessage{Type: protocol.ControlUpgradeAgent, ProtocolVersion: protocol.Version, TargetVersion: targetVersion})
}

func (m *Manager) Request(nodeID string, message protocol.ControlMessage, timeout time.Duration) (protocol.ControlMessage, error) {
	m.mu.Lock()
	control := m.agents[nodeID]
	if control == nil {
		m.mu.Unlock()
		return protocol.ControlMessage{}, ErrAgentOffline
	}
	requestID, err := id.Token(18)
	if err != nil {
		m.mu.Unlock()
		return protocol.ControlMessage{}, err
	}
	message.RequestID = requestID
	result := make(chan protocol.ControlMessage, 1)
	m.requests[requestID] = result
	m.mu.Unlock()
	defer func() { m.mu.Lock(); delete(m.requests, requestID); m.mu.Unlock() }()
	if err := control.send(message); err != nil {
		return protocol.ControlMessage{}, err
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	select {
	case response := <-result:
		if response.ErrorCode != "" {
			return response, errors.New(response.ErrorCode)
		}
		return response, nil
	case <-time.After(timeout):
		return protocol.ControlMessage{}, context.DeadlineExceeded
	}
}

func (m *Manager) ResolveRequest(message protocol.ControlMessage) bool {
	if message.RequestID == "" {
		return false
	}
	m.mu.Lock()
	result := m.requests[message.RequestID]
	m.mu.Unlock()
	if result == nil {
		return false
	}
	select {
	case result <- message:
	default:
	}
	return true
}

// ConfigureOfficialQuota is called at startup before any sessions are accepted.
func (m *Manager) ConfigureOfficialQuota(concurrent int, admit func(string) (bool, error)) {
	m.officialConcurrent = concurrent
	m.admitHour = admit
}

func (m *Manager) Create(input CreateInput) (CreateResult, error) {
	cliTicket, err := id.Token(32)
	if err != nil {
		return CreateResult{}, err
	}
	agentTicket, err := id.Token(32)
	if err != nil {
		return CreateResult{}, err
	}
	sessionToken, err := id.Token(18)
	if err != nil {
		return CreateResult{}, err
	}
	now := time.Now().UTC()
	session := &Session{WorkspaceID: input.WorkspaceID, external: input.Gateway != nil, ID: "ts_" + sessionToken, NodeID: input.NodeID, ServiceID: input.ServiceID, AuditID: input.AuditID, TokenID: input.TokenID, UserID: input.UserID, ResourceID: input.ResourceID, GrantID: input.GrantID, ConsoleHash: input.ConsoleHash, grantUntil: input.GrantUntil, Web: input.ResourceID != "", Status: "WAITING_AGENT", CreatedAt: now, ExpiresAt: now.Add(m.ticketTTL), cliTicket: sha256.Sum256([]byte(cliTicket)), agentTicket: sha256.Sum256([]byte(agentTicket)), done: make(chan struct{}), ready: make(chan struct{}), relayDone: make(chan struct{})}

	setup := input.Setup
	if setup == nil {
		setup = context.Background()
	}
	if !session.grantUntil.IsZero() && session.grantUntil.Before(session.ExpiresAt) {
		session.ExpiresAt = session.grantUntil
	}
	if setup.Err() != nil || !time.Now().Before(session.ExpiresAt) {
		return CreateResult{}, ErrUserRevoked
	}
	m.mu.Lock()
	// CloseUser may run after CLI authentication but before this session is inserted.
	if revokedAt, revoked := m.revokedWorkspaceWeb[input.WorkspaceID]; session.Web && revoked && !input.AuthenticatedAt.After(revokedAt) {
		m.mu.Unlock()
		return CreateResult{}, ErrUserRevoked
	}
	if revokedAt, revoked := m.revokedMembership[[2]string{input.WorkspaceID, input.UserID}]; revoked && !input.AuthenticatedAt.After(revokedAt) {
		m.mu.Unlock()
		return CreateResult{}, ErrUserRevoked
	}
	if revokedAt, revoked := m.revokedAt[input.UserID]; input.UserID != "" && revoked && !input.AuthenticatedAt.After(revokedAt) {
		m.mu.Unlock()
		return CreateResult{}, ErrUserRevoked
	}
	if revokedAt, revoked := m.revokedTokens[input.TokenID]; input.TokenID != "" && revoked && !input.AuthenticatedAt.After(revokedAt) {
		m.mu.Unlock()
		return CreateResult{}, ErrUserRevoked
	}
	if revokedAt, revoked := m.revokedServices[input.ServiceID]; input.ServiceID != "" && revoked && !input.AuthenticatedAt.After(revokedAt) {
		m.mu.Unlock()
		return CreateResult{}, ErrUserRevoked
	}
	if revokedAt, revoked := m.revokedConsoles[input.ConsoleHash]; input.ConsoleHash != "" && revoked && !input.AuthenticatedAt.After(revokedAt) {
		m.mu.Unlock()
		return CreateResult{}, ErrUserRevoked
	}
	control := m.agents[input.NodeID]
	if control == nil {
		m.mu.Unlock()
		return CreateResult{}, ErrAgentOffline
	}
	session.owner = control
	session.operation = input.Operation
	if input.Gateway != nil {
		if input.Ingress == nil {
			input.Ingress = input.Gateway
		}
		if !input.Gateway.CanPair(*input.Ingress) || (input.Gateway.Mesh != "" && input.AgentChoice != control.choice) {
			m.mu.Unlock()
			return CreateResult{}, errors.New("gateway selection changed")
		}
		if m.GatewayLimit != nil && input.Gateway.Mesh != "" {
			for _, g := range []Gateway{*input.Ingress, *input.Gateway} {
				if m.gatewayActive[g.ID] >= m.GatewayLimit(g) {
					m.mu.Unlock()
					return CreateResult{}, errors.New("gateway draining or saturated")
				}
				if input.Ingress.ID == input.Gateway.ID {
					break
				}
			}
		}
		session.ingressID = input.Ingress.ID
		session.agentID = input.Gateway.ID
	}
	if input.Gateway != nil && input.Gateway.Official {
		if input.WorkspaceID == "" || m.admitHour == nil {
			m.mu.Unlock()
			return CreateResult{}, errors.New("official quota unavailable")
		}
		if m.officialActive[input.WorkspaceID] >= m.officialConcurrent {
			m.mu.Unlock()
			return CreateResult{}, ErrOfficialQuota
		}
		session.official = true
	}
	if session.Web {
		if input.UserID == "" || input.AuditID == "" || m.webActive >= 64 || m.webUsers[input.UserID] >= webUserActiveLimit || m.webResources[input.ResourceID] >= 8 {
			m.mu.Unlock()
			return CreateResult{}, ErrWebLimit
		}
		m.pruneWebRates(now)
		if len(m.webStarted) >= webGlobalStartsPerMinute || len(m.webUserStarted[input.UserID]) >= webUserStartsPerMinute {
			m.mu.Unlock()
			return CreateResult{}, ErrWebRateLimit
		}
		m.webStarted = append(m.webStarted, now)
		m.webUserStarted[input.UserID] = append(m.webUserStarted[input.UserID], now)
		m.webActive++
		m.webUsers[input.UserID]++
		m.webResources[input.ResourceID]++
	}
	if session.official {
		m.officialActive[input.WorkspaceID]++
	}
	m.countGateways(session, 1)
	m.sessions[session.ID] = session
	session.timer = time.AfterFunc(time.Until(session.ExpiresAt), func() { m.finish(session, "EXPIRED", "ticket_expired") })
	m.mu.Unlock()

	if session.official {
		allowed, err := m.admitHour(input.WorkspaceID)
		if err != nil || !allowed {
			if err == nil {
				err = ErrOfficialQuota
			}
			m.finish(session, "FAILED", "official_quota_denied")
			return CreateResult{SessionID: session.ID}, err
		}
	}
	if input.Gateway != nil {
		if err := m.reserve(setup, session, *input.Ingress, *input.Gateway); err != nil {
			m.finish(session, "FAILED", "gateway_unavailable")
			return CreateResult{SessionID: session.ID}, err
		}
	}
	m.mu.Lock()
	invalid := terminal(session.Status) || control != m.agents[session.NodeID] || setup.Err() != nil || !time.Now().Before(session.ExpiresAt)
	m.mu.Unlock()
	if invalid {
		m.finish(session, "FAILED", "authorization_ended")
		return CreateResult{SessionID: session.ID}, ErrUserRevoked
	}
	command := protocol.ControlMessage{Type: protocol.ControlOpenTunnel, WebTunnel: session.Web, ProtocolVersion: protocol.Version, SessionID: session.ID, ServiceID: input.ServiceID, Ticket: agentTicket, RelayURL: input.RelayURL, Endpoint: &input.Endpoint}
	if input.Gateway != nil {
		command.GatewayOrigin = input.Gateway.AgentAddress()
	}
	command.StreamFIN = input.StreamFIN && control.fin && !session.Web
	if err := control.send(command); err != nil {
		m.finish(session, "FAILED", "control_send_failed")
		if session.Web {
			return CreateResult{SessionID: session.ID}, fmt.Errorf("send tunnel command: %w", err)
		}
		return CreateResult{}, fmt.Errorf("send tunnel command: %w", err)
	}
	return CreateResult{SessionID: session.ID, CLITicket: cliTicket, ExpiresAt: session.ExpiresAt, StreamFIN: command.StreamFIN}, nil
}

// Called with m.mu held. A Controller restart resets these in-memory limits.
func (m *Manager) pruneWebRates(now time.Time) {
	cutoff := now.Add(-time.Minute)
	prune := func(items []time.Time) []time.Time {
		index := 0
		for index < len(items) && !items[index].After(cutoff) {
			index++
		}
		return items[index:]
	}
	m.webStarted = prune(m.webStarted)
	for user, items := range m.webUserStarted {
		items = prune(items)
		if len(items) == 0 {
			delete(m.webUserStarted, user)
		} else {
			m.webUserStarted[user] = items
		}
	}
}

func (m *Manager) Get(sessionID, tokenID string) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[sessionID]
	if session == nil || session.TokenID != tokenID {
		return Status{}, ErrSessionAbsent
	}
	return Status{ID: session.ID, Status: session.Status, CloseReason: session.Reason, ExpiresAt: session.ExpiresAt}, nil
}

func (m *Manager) Attach(sessionID, ticket string, connection net.Conn) (<-chan struct{}, error) {
	ticketHash := sha256.Sum256([]byte(ticket))
	m.mu.Lock()
	session := m.sessions[sessionID]
	if session == nil || session.external || terminal(session.Status) || time.Now().After(session.ExpiresAt) {
		m.mu.Unlock()
		return nil, ErrTicket
	}
	role := ""
	if subtle.ConstantTimeCompare(ticketHash[:], session.cliTicket[:]) == 1 && !session.cliUsed {
		role, session.cliUsed, session.cliConn = "cli", true, connection
	} else if subtle.ConstantTimeCompare(ticketHash[:], session.agentTicket[:]) == 1 && !session.agentUsed {
		role, session.agentUsed, session.agentConn = "agent", true, connection
	}
	if role == "" {
		m.mu.Unlock()
		return nil, ErrTicket
	}
	if role == "agent" {
		session.Status = "CONNECTING"
	}
	ready := session.cliConn != nil && session.agentConn != nil
	if ready {
		session.Status = "CONNECTED"
		session.ConnectedAt = time.Now().UTC()
		if !session.Web {
			session.readyOnce.Do(func() { close(session.ready) })
		}
		if session.timer != nil {
			session.timer.Stop()
		}
		m.armLifetime(session)
	}
	done := session.done
	m.mu.Unlock()
	if ready {
		if session.Web {
			if m.hooks.WebConnected == nil {
				session.relayDoneOnce.Do(func() { close(session.relayDone) })
				m.finish(session, "FAILED", "audit_activation_failed")
				return nil, errors.New("web audit activation is unavailable")
			}
			if err := m.hooks.WebConnected(session.AuditID, session.ID); err != nil {
				session.relayDoneOnce.Do(func() { close(session.relayDone) })
				m.finish(session, "FAILED", "audit_activation_failed")
				return nil, fmt.Errorf("activate web audit: %w", err)
			}
			m.mu.Lock()
			active := !terminal(session.Status)
			session.readyOnce.Do(func() { close(session.ready) })
			m.mu.Unlock()
			if !active {
				session.relayDoneOnce.Do(func() { close(session.relayDone) })
				return nil, ErrSessionAbsent
			}
		} else if m.hooks.Connected != nil {
			m.hooks.Connected(session.AuditID, session.TokenID, session.ID)
		}
		go m.relay(session)
	}
	return done, nil
}

func (m *Manager) Fail(nodeID, sessionID, reason string) {
	m.mu.Lock()
	session := m.sessions[sessionID]
	m.mu.Unlock()
	if session != nil && session.NodeID == nodeID {
		m.finish(session, "FAILED", sanitizeReason(reason))
	}
}

func (m *Manager) Close(sessionID, reason string) {
	m.mu.Lock()
	session := m.sessions[sessionID]
	m.mu.Unlock()
	if session != nil {
		m.finish(session, "CLOSED", sanitizeReason(reason))
	}
}

func (m *Manager) CloseUser(userID, reason string) {
	m.CloseWorkspaceUser("", userID, reason)
}
func (m *Manager) CloseWorkspaceUser(workspaceID, userID, reason string) {
	m.mu.Lock()
	if workspaceID == "" {
		m.revokedAt[userID] = time.Now()
	} else {
		m.revokedMembership[[2]string{workspaceID, userID}] = time.Now()
	}
	var sessions []*Session
	for _, session := range m.sessions {
		if session.UserID == userID && (workspaceID == "" || session.WorkspaceID == workspaceID) && !terminal(session.Status) {
			sessions = append(sessions, session)
		}
	}
	m.mu.Unlock()
	for _, session := range sessions {
		m.finish(session, "CLOSED", sanitizeReason(reason))
	}
}

// CloseToken ends Relay connections created with one CLI identity credential.
// The timestamp also prevents an in-flight request authenticated before logout
// from creating a new connection after the revocation completed.
func (m *Manager) CloseToken(tokenID, reason string) {
	m.mu.Lock()
	m.revokedTokens[tokenID] = time.Now()
	var sessions []*Session
	for _, session := range m.sessions {
		if session.TokenID == tokenID && !terminal(session.Status) {
			sessions = append(sessions, session)
		}
	}
	m.mu.Unlock()
	for _, session := range sessions {
		m.finish(session, "CLOSED", sanitizeReason(reason))
	}
}

func (m *Manager) CloseService(serviceID, reason string) {
	m.mu.Lock()
	m.revokedServices[serviceID] = time.Now()
	var sessions []*Session
	for _, session := range m.sessions {
		if session.ServiceID == serviceID && !terminal(session.Status) {
			sessions = append(sessions, session)
		}
	}
	m.mu.Unlock()
	for _, session := range sessions {
		m.finish(session, "CLOSED", sanitizeReason(reason))
	}
}

func (m *Manager) CloseConsole(hash, reason string) {
	m.mu.Lock()
	m.revokedConsoles[hash] = time.Now()
	var sessions []*Session
	for _, s := range m.sessions {
		if s.ConsoleHash == hash && !terminal(s.Status) {
			sessions = append(sessions, s)
		}
	}
	m.mu.Unlock()
	for _, s := range sessions {
		m.finish(s, "CLOSED", sanitizeReason(reason))
	}
}

func (m *Manager) relay(session *Session) {
	type result struct {
		direction string
		bytes     int64
	}
	results := make(chan result, 2)
	go func() {
		n, _ := io.Copy(session.agentConn, session.cliConn)
		results <- result{direction: "up", bytes: n}
	}()
	go func() {
		n, _ := io.Copy(session.cliConn, session.agentConn)
		results <- result{direction: "down", bytes: n}
	}()
	first := <-results
	if first.direction == "up" {
		session.bytesUp.Add(first.bytes)
	} else {
		session.bytesDown.Add(first.bytes)
	}
	_ = session.cliConn.Close()
	_ = session.agentConn.Close()
	second := <-results
	if second.direction == "up" {
		session.bytesUp.Add(second.bytes)
	} else {
		session.bytesDown.Add(second.bytes)
	}
	session.relayDoneOnce.Do(func() { close(session.relayDone) })
	// Once both relay peers are connected, either stream ending is a peer
	// disconnect. Establishment, Agent-offline, and target-dial failures are
	// finalized on their dedicated paths before this relay completes.
	m.finish(session, "CLOSED", "peer_closed")
}

// Both endpoints consume capacity. A local route occupies one slot.
// Called under m.mu at insertion and once on terminal transition.
func (m *Manager) countGateways(s *Session, delta int) {
	if s.ingressID != "" {
		m.gatewayActive[s.ingressID] += delta
	}
	if s.agentID != "" && s.agentID != s.ingressID {
		m.gatewayActive[s.agentID] += delta
	}
}

func (m *Manager) finish(session *Session, status, reason string) {
	session.finishOnce.Do(func() {
		m.mu.Lock()
		session.Status = status
		session.Reason = reason
		session.ClosedAt = time.Now().UTC()
		m.countGateways(session, -1)
		if session.official {
			m.officialActive[session.WorkspaceID]--
			if m.officialActive[session.WorkspaceID] == 0 {
				delete(m.officialActive, session.WorkspaceID)
			}
		}
		if session.timer != nil {
			session.timer.Stop()
		}
		if session.lifeTimer != nil {
			session.lifeTimer.Stop()
		}
		if session.Web {
			m.webActive--
			m.webUsers[session.UserID]--
			m.webResources[session.ResourceID]--
			if m.webUsers[session.UserID] == 0 {
				delete(m.webUsers, session.UserID)
			}
			if m.webResources[session.ResourceID] == 0 {
				delete(m.webResources, session.ResourceID)
			}
		}
		connected := !session.ConnectedAt.IsZero()
		session.readyOnce.Do(func() { close(session.ready) })
		remote, secondary := session.remote, session.secondary
		cli, agent := session.cliConn, session.agentConn
		m.mu.Unlock()
		if secondary != nil {
			secondary.CloseNow()
		}
		if remote != nil {
			remote.CloseNow()
		}
		if cli != nil {
			_ = cli.Close()
		}
		if agent != nil {
			_ = agent.Close()
		}
		close(session.done)
		if session.Web && m.hooks.WebFinalized != nil {
			go func() {
				if connected && !session.external {
					<-session.relayDone
				}
				m.hooks.WebFinalized(session.AuditID, status, reason, session.ID, session.bytesUp.Load(), session.bytesDown.Load())
			}()
		} else if !session.Web && m.hooks.Finalized != nil {
			go m.hooks.Finalized(session.AuditID, status, reason, session.ID, session.bytesUp.Load(), session.bytesDown.Load())
		}
		time.AfterFunc(5*time.Minute, func() {
			m.mu.Lock()
			if m.sessions[session.ID] == session {
				delete(m.sessions, session.ID)
			}
			m.mu.Unlock()
		})
	})
}

func terminal(status string) bool {
	return status == "CLOSED" || status == "FAILED" || status == "EXPIRED"
}

func sanitizeReason(reason string) string {
	switch reason {
	case "service_not_found", "container_unavailable", "connection_refused", "dial_timeout", "permission_denied", "agent_offline", "client_closed", "target_closed", "account_disabled", "password_changed", "cli_logout", "console_logout", "grant_expired", "grant_revoked", "passkey_revoked", "member_removed", "web_lifetime", "web_idle", "web_cancelled", "resource_revoked", "audit_activation_failed":
		return reason
	default:
		return "tunnel_failed"
	}
}

// Called with m.mu held. CLI grant time includes both reservation handshakes.
func (m *Manager) armLifetime(s *Session) {
	if s.Web {
		limit := 5 * time.Minute
		if s.operation == "websocket" {
			limit = time.Hour
		}
		s.lifeTimer = time.AfterFunc(limit, func() { m.finish(s, "CLOSED", "web_lifetime") })
	} else if !s.grantUntil.IsZero() {
		s.lifeTimer = time.AfterFunc(time.Until(s.grantUntil), func() { m.finish(s, "CLOSED", "grant_expired") })
	}
}
