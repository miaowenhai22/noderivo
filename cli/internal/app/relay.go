package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/miaonex/noderivo/internal/gateway"
	"io"
	"net"

	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type RelayTransport struct {
	Client    *Client
	Grant     *CLIGrantIdentity
	Version   string
	Err       io.Writer
	OnSession func(TunnelSession, int)
}

type relayTunnel struct {
	cancel    context.CancelFunc
	listener  net.Listener
	done      chan error
	wait      sync.WaitGroup
	localPort int
	mu        sync.Mutex
	lastErr   string
}

func (r RelayTransport) Start(parent context.Context, plan ConnectPlan, localPort int) (Tunnel, error) {
	if plan.Transport.Type != "relay" || r.Client == nil {
		return nil, errors.New("connect plan does not contain a Relay target")
	}
	if localPort < 0 || localPort > 65535 {
		return nil, errors.New("invalid local port")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)))
	if err != nil {
		return nil, fmt.Errorf("listen on local tunnel port: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	tunnel := &relayTunnel{cancel: cancel, listener: listener, done: make(chan error, 1), localPort: listener.Addr().(*net.TCPAddr).Port}
	go tunnel.serve(ctx, r, plan)
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	return tunnel, nil
}

func (t *relayTunnel) serve(ctx context.Context, transport RelayTransport, plan ConnectPlan) {
	var serveErr error
	defer func() {
		t.wait.Wait()
		t.done <- serveErr
		close(t.done)
	}()
	for {
		connection, err := t.listener.Accept()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				serveErr = err
			}
			return
		}
		t.wait.Add(1)
		go func() {
			defer t.wait.Done()
			defer connection.Close()
			if err := transport.forward(ctx, plan, t.localPort, connection); err != nil && ctx.Err() == nil {
				t.mu.Lock()
				t.lastErr = err.Error()
				t.mu.Unlock()
				if transport.Err != nil {
					fmt.Fprintf(transport.Err, "tunnel connection failed: %v\n", err)
				}
			}
		}()
	}
}

func (r RelayTransport) forward(ctx context.Context, plan ConnectPlan, localPort int, local net.Conn) error {
	serviceID := plan.ServiceID
	if serviceID == "" {
		serviceID = plan.Service.ID
	}
	proof, err := r.Grant.proof(serviceID)
	if err != nil {
		return err
	}
	created, err := r.Client.CreateTunnelSessionWithGrant(ctx, serviceID, localPort, r.Version, proof)
	if err != nil {
		return err
	}
	if r.OnSession != nil {
		r.OnSession(created, localPort)
	}
	var relayURL string
	if created.GatewayOrigin != "" {
		relayURL, err = gateway.Endpoint(created.GatewayOrigin, gateway.RelayPath)
	} else {
		relayURL, err = r.Client.RelayURL(created.RelayURL)
	}
	if err != nil {
		return err
	}
	parsed, err := url.Parse(relayURL)
	if err != nil {
		return err
	}
	query := parsed.Query()
	query.Set("session_id", created.SessionID)
	parsed.RawQuery = query.Encode()
	connection, err := gateway.Dial(ctx, parsed.String(), created.Ticket)
	if err != nil {
		if ctx.Err() == nil {
			r.Client.selector.ReportDialFailure(created.chosen)
		}
		return fmt.Errorf("connect relay: %w", err)
	}
	defer connection.Close(websocket.StatusNormalClosure, "local client closed")
	connection.SetReadLimit(1 << 20)
	if err := r.waitConnected(ctx, created.SessionID); err != nil {
		return err
	}
	relay := websocket.NetConn(ctx, connection, websocket.MessageBinary)
	defer relay.Close()
	if created.StreamFIN {
		return gateway.CopyFIN(ctx, local, relay)
	}
	return copyRelay(local, relay)
}

func (r RelayTransport) waitConnected(ctx context.Context, sessionID string) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	for {
		status, err := r.Client.TunnelSessionStatus(ctx, sessionID)
		if err != nil {
			return err
		}
		switch status.Status {
		case "CONNECTED":
			return nil
		case "FAILED", "EXPIRED", "CLOSED":
			if status.CloseReason == "" {
				status.CloseReason = strings.ToLower(status.Status)
			}
			return fmt.Errorf("relay session %s: %s", strings.ToLower(status.Status), status.CloseReason)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("timed out waiting for the Agent relay")
		case <-ticker.C:
		}
	}
}

func copyRelay(left, right net.Conn) error {
	results := make(chan error, 2)
	go func() { _, err := io.Copy(left, right); results <- err }()
	go func() { _, err := io.Copy(right, left); results <- err }()
	first := <-results
	_ = left.Close()
	_ = right.Close()
	<-results
	if first != nil && !errors.Is(first, net.ErrClosed) && !errors.Is(first, context.Canceled) {
		return first
	}
	return nil
}

func (t *relayTunnel) Done() <-chan error { return t.done }
func (t *relayTunnel) LocalPort() int     { return t.localPort }

func (t *relayTunnel) Stop() error {
	t.cancel()
	_ = t.listener.Close()
	select {
	case <-t.done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("Relay tunnel did not stop")
	}
}

func (t *relayTunnel) ErrorOutput() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(t.lastErr)
}
