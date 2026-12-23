package tunnel

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/id"
)

type Gateway struct {
	ID          string `json:"id,omitempty"`
	Region      string `json:"region,omitempty"`
	Mesh        string `json:"mesh,omitempty"`
	AgentOrigin string `json:"agent_origin,omitempty"`
	Priority    int    `json:"priority,omitempty"`
	NoIngress   bool   `json:"no_ingress,omitempty"`
	NoAgent     bool   `json:"no_agent,omitempty"`

	Official bool   `json:"official,omitempty"`
	Zone     string `json:"access_zone"`
	Origin   string `json:"origin"`
	Key      string `json:"key"`
}

func (g Gateway) AgentAddress() string {
	if g.AgentOrigin != "" {
		return g.AgentOrigin
	}
	return g.Origin
}
func (g Gateway) SameNetwork(other Gateway) bool {
	return g == other || (g.Mesh != "" && g.Mesh == other.Mesh && g.ID != "" && other.ID != "" && g.ID != other.ID && g.Official == other.Official && g.Zone == other.Zone)
}
func (g Gateway) CanPair(ingress Gateway) bool {
	return !g.NoAgent && !ingress.NoIngress && g.SameNetwork(ingress)
}

// Only control sockets live on the Controller. Closing either one
// releases the corresponding reservation, including on revocation.
func (m *Manager) reserve(parent context.Context, s *Session, ingress, destination Gateway) error {
	deadline := time.Now().Add(8 * time.Second)
	if s.ExpiresAt.Before(deadline) {
		deadline = s.ExpiresAt
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	req := gateway.Reservation{Session: s.ID, ClientHash: hex.EncodeToString(s.cliTicket[:]), AgentHash: hex.EncodeToString(s.agentTicket[:])}
	if ingress != destination {
		nonce, err := id.Token(32)
		if err != nil {
			return err
		}
		resource := s.ResourceID
		if resource == "" {
			resource = s.ServiceID
		}
		req.Binding = &gateway.Binding{Session: s.ID, Workspace: s.WorkspaceID, Resource: resource, Ingress: ingress.ID, Target: destination.ID, Operation: s.operation, Deadline: s.ExpiresAt.UnixMilli(), Nonce: nonce}
	}
	first, err := reserveAt(ctx, destination, req)
	if err != nil {
		return err
	}
	var second *websocket.Conn
	if req.Binding != nil {
		second, err = reserveAt(ctx, ingress, req)
		if err != nil {
			first.CloseNow()
			return err
		}
	}
	m.mu.Lock()
	if ctx.Err() != nil || terminal(s.Status) || s.owner != m.agents[s.NodeID] {
		m.mu.Unlock()
		first.CloseNow()
		if second != nil {
			second.CloseNow()
		}
		return ErrUserRevoked
	}
	s.remote, s.secondary = first, second
	m.mu.Unlock()
	go m.monitor(s, first)
	if second != nil {
		go m.monitor(s, second)
	}
	return nil
}
func reserveAt(ctx context.Context, g Gateway, req gateway.Reservation) (*websocket.Conn, error) {
	endpoint, err := gateway.Endpoint(g.Origin, gateway.ControlPath)
	if err != nil {
		return nil, err
	}
	c, err := gateway.Dial(ctx, endpoint, g.Key)
	if err != nil {
		return nil, errors.New("gateway unavailable")
	}
	c.SetReadLimit(4096)
	var reply gateway.Event
	expected := "reserved"
	if req.Binding != nil {
		expected = "reserved_peer"
	}
	if wsjson.Write(ctx, c, req) != nil || wsjson.Read(ctx, c, &reply) != nil || reply.State != expected {
		c.CloseNow()
		return nil, errors.New("gateway reservation rejected")
	}
	return c, nil
}

func (m *Manager) monitor(s *Session, c *websocket.Conn) {
	seen := false
	reason := "gateway_disconnected"
	status := "FAILED"
	defer func() { m.finish(s, status, reason) }()
	for {
		var event gateway.Event
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := wsjson.Read(ctx, c, &event)
		cancel()
		if err != nil {
			return
		}
		m.mu.Lock()
		if terminal(s.Status) {
			m.mu.Unlock()
			return
		}
		switch event.State {
		case "connected":
			if seen || !s.ConnectedAt.IsZero() || !time.Now().Before(s.ExpiresAt) {
				m.mu.Unlock()
				return
			}
			seen = true
			s.connectedSides++
			if s.secondary != nil && s.connectedSides == 1 {
				m.mu.Unlock()
				continue
			}
			status = "CLOSED"
			s.Status = "CONNECTED"
			s.ConnectedAt = time.Now().UTC()
			s.timer.Stop()
			m.armLifetime(s)
			m.mu.Unlock()
			if s.Web {
				if m.hooks.WebConnected == nil || m.hooks.WebConnected(s.AuditID, s.ID) != nil {
					m.finish(s, "FAILED", "audit_activation_failed")
					return
				}
			} else if m.hooks.Connected != nil {
				m.hooks.Connected(s.AuditID, s.TokenID, s.ID)
			}
			m.mu.Lock()
			revoked := terminal(s.Status) || s.owner != m.agents[s.NodeID] || !time.Now().Before(s.ExpiresAt)
			m.mu.Unlock()
			if revoked {
				return
			}
			ack, stop := context.WithTimeout(context.Background(), 3*time.Second)
			err := wsjson.Write(ack, s.remote, gateway.Event{State: "start"})
			if err == nil && s.secondary != nil {
				err = wsjson.Write(ack, s.secondary, gateway.Event{State: "start"})
			}
			stop()
			if err != nil {
				return
			}
			s.readyOnce.Do(func() { close(s.ready) })
		case "active", "closed":
			if !seen || s.ConnectedAt.IsZero() || event.Up < 0 || event.Down < 0 {
				m.mu.Unlock()
				return
			}
			status = "CLOSED"
			s.bytesUp.Store(max(s.bytesUp.Load(), event.Up))
			s.bytesDown.Store(max(s.bytesDown.Load(), event.Down))
			m.mu.Unlock()
			if event.State == "closed" {
				// The destination can finish before the last HTTP/2 DATA
				// reaches ingress. Its clean close is not revocation.
				// Wait for ingress to confirm delivery or fail closed.
				if s.secondary != nil && c == s.remote {
					select {
					case <-s.done:
						return
					case <-time.After(5 * time.Second):
					}
				}
				reason = "peer_closed"
				return
			}
		default:
			m.mu.Unlock()
			return
		}
	}
}
