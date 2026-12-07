package tunnel

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/miaonex/noderivo/internal/gateway"
)

type Gateway struct {
	Official bool   `json:"official,omitempty"`
	Zone     string `json:"access_zone"`
	Origin   string `json:"origin"`
	Key      string `json:"key"`
}

// Only the control socket lives on Controller. Closing it tears down both
// gateway peers, including on authorization revocation and Controller exit.
func (m *Manager) reserve(s *Session, g Gateway) error {
	endpoint, err := gateway.Endpoint(g.Origin, gateway.ControlPath)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := gateway.Dial(ctx, endpoint, g.Key)
	if err != nil {
		return errors.New("gateway unavailable")
	}
	c.SetReadLimit(4096)
	req := gateway.Reservation{Session: s.ID, ClientHash: hex.EncodeToString(s.cliTicket[:]), AgentHash: hex.EncodeToString(s.agentTicket[:])}
	var reply gateway.Event
	if wsjson.Write(ctx, c, req) != nil || wsjson.Read(ctx, c, &reply) != nil || reply.State != "reserved" {
		c.CloseNow()
		return errors.New("gateway reservation rejected")
	}
	m.mu.Lock()
	if terminal(s.Status) {
		m.mu.Unlock()
		c.CloseNow()
		return ErrUserRevoked
	}
	s.remote = c
	m.mu.Unlock()
	go m.monitor(s, c)
	return nil
}

func (m *Manager) monitor(s *Session, c *websocket.Conn) {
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
			if !s.ConnectedAt.IsZero() {
				m.mu.Unlock()
				return
			}
			status = "CLOSED"
			s.Status = "CONNECTED"
			s.ConnectedAt = time.Now().UTC()
			s.timer.Stop()
			if s.Web {
				s.lifeTimer = time.AfterFunc(5*time.Minute, func() { m.finish(s, "CLOSED", "web_lifetime") })
			} else if s.maxLifetime > 0 {
				s.lifeTimer = time.AfterFunc(s.maxLifetime, func() { m.finish(s, "CLOSED", "grant_expired") })
			}
			m.mu.Unlock()
			if s.Web {
				if m.hooks.WebConnected == nil || m.hooks.WebConnected(s.AuditID, s.ID) != nil {
					m.finish(s, "FAILED", "audit_activation_failed")
					return
				}
			} else if m.hooks.Connected != nil {
				m.hooks.Connected(s.AuditID, s.TokenID, s.ID)
			}
			ack, stop := context.WithTimeout(context.Background(), 3*time.Second)
			err := wsjson.Write(ack, c, gateway.Event{State: "start"})
			stop()
			if err != nil {
				return
			}
			s.readyOnce.Do(func() { close(s.ready) })
		case "active", "closed":
			if s.ConnectedAt.IsZero() || event.Up < s.bytesUp.Load() || event.Down < s.bytesDown.Load() {
				m.mu.Unlock()
				return
			}
			s.bytesUp.Store(event.Up)
			s.bytesDown.Store(event.Down)
			m.mu.Unlock()
			if event.State == "closed" {
				reason = "peer_closed"
				return
			}
		default:
			m.mu.Unlock()
			return
		}
	}
}
