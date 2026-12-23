package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/miaonex/noderivo/agent/internal/endpoint"
	agentUpdate "github.com/miaonex/noderivo/agent/internal/update"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/internal/protocol"
)

type Runner struct {
	selected          string
	selector          *gateway.Selector
	BaseURL           string
	Token             string
	Version           string
	HeartbeatInterval time.Duration
	InventoryInterval time.Duration
	CollectInventory  func() (protocol.Inventory, error)
	RefreshReport     func(context.Context) (time.Time, error)
	Dialer            endpoint.Dialer
	Logger            *slog.Logger
	Upgrades          *agentUpdate.Requester
}

type sender struct {
	mu         sync.Mutex
	connection *websocket.Conn
}

func (r Runner) Run(ctx context.Context) {
	if r.Logger == nil {
		r.Logger = slog.Default()
	}
	r.selector = &gateway.Selector{}
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := r.connect(ctx)
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		if ctx.Err() != nil {
			return
		}
		r.Logger.Warn("control connection closed", "error", err, "retry_in", backoff)
		jitter := time.Duration(rand.Int64N(max(int64(backoff/4), 1)))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff + jitter):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (r Runner) connect(parent context.Context) error {
	controlURL, err := websocketURL(r.BaseURL, "/api/v1/agent/control")
	if err != nil {
		return err
	}
	header := http.Header{}
	mode := os.Getenv("NODERIVO_AGENT_GATEWAY")
	if mode == "" {
		mode = "auto"
	}
	if r.selector == nil {
		r.selector = &gateway.Selector{}
	}
	selected, err := r.pick(parent, mode)
	if err != nil {
		return err
	}
	r.selected = selected
	if selected != "" {
		header.Set("X-Noderivo-Gateway", selected)
		decision := r.selector.Explain()
		for _, m := range decision.Measurements {
			if m.ID == selected && m.State == "healthy" {
				header.Set("X-Noderivo-Selection", decision.Reason)
				header.Set("X-Noderivo-Probe-Ms", strconv.Itoa(m.RTT))
				break
			}
		}
	}
	header.Set("X-Noderivo-Stream", "fin/1")
	header.Set("Authorization", "Bearer "+r.Token)
	header.Set("X-Noderivo-Control", protocol.GatewayProtocol)
	connection, response, err := websocket.Dial(parent, controlURL, &websocket.DialOptions{HTTPHeader: header, CompressionMode: websocket.CompressionDisabled})
	if err != nil && response != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("dial control WebSocket: %w", err)
	}
	defer connection.Close(websocket.StatusNormalClosure, "agent control closed")
	connection.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(parent)
	var tunnels sync.WaitGroup
	defer func() {
		cancel()
		tunnels.Wait()
	}()
	var active atomic.Int32
	if selected != "" {
		tunnels.Add(1)
		go func() {
			defer tunnels.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(12*time.Second + time.Duration(rand.Int64N(int64(3*time.Second)))):
				}
				id, err := r.pick(ctx, mode)
				if err != nil {
					continue
				}
				if id != selected && active.Load() == 0 {
					cancel()
					return
				}
			}
		}()
	}
	writer := &sender{connection: connection}
	if err := r.sendInventory(ctx, writer); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.Logger.Warn("report inventory", "error", err)
	}
	heartbeatInterval := r.HeartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = 30 * time.Second
	}
	go func() {
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			message := protocol.ControlMessage{Type: protocol.ControlHeartbeat, ProtocolVersion: protocol.Version, AgentVersion: r.Version, SentAt: time.Now().UTC()}
			if err := writer.write(ctx, message); err != nil {
				cancel()
				return
			}
			if err := r.reportUpgradeStatus(ctx, writer); err != nil {
				r.Logger.Warn("report upgrade status", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	if r.CollectInventory != nil {
		inventoryInterval := r.InventoryInterval
		if inventoryInterval <= 0 {
			inventoryInterval = 10 * time.Minute
		}
		go func() {
			ticker := time.NewTicker(inventoryInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := r.sendInventory(ctx, writer); err != nil {
						r.Logger.Warn("reconcile inventory", "error", err)
					}
				}
			}
		}()
	}

	for {
		var message protocol.ControlMessage
		if err := wsjson.Read(ctx, connection, &message); err != nil {
			return err
		}
		if message.ProtocolVersion != protocol.Version {
			return errors.New("unsupported control protocol")
		}
		switch message.Type {
		case protocol.ControlOpenTunnel:
			active.Add(1)
			tunnels.Add(1)
			go func() {
				defer tunnels.Done()
				defer active.Add(-1)
				if err := r.openTunnel(ctx, message); err != nil && ctx.Err() == nil {
					code := classifyTunnelError(err)
					_ = writer.write(ctx, protocol.ControlMessage{Type: protocol.ControlTunnelFailed, ProtocolVersion: protocol.Version, SessionID: message.SessionID, ErrorCode: code})
					r.Logger.Warn("tunnel failed", "session_id", message.SessionID, "error_code", code, "error", err)
				}
			}()
		case protocol.ControlCloseTunnel:
			// V1 closes data connections from the Controller side. The command is
			// reserved so the control protocol does not need to change later.
		case protocol.ControlUpgradeAgent:
			status, code := "ACCEPTED", ""
			if r.Upgrades == nil {
				status, code = "FAILED", "updater_unavailable"
			} else if err := r.Upgrades.Request(message.TargetVersion); err != nil {
				status, code = "FAILED", "request_rejected"
				r.Logger.Warn("request Agent upgrade", "target_version", message.TargetVersion, "error", err)
			}
			_ = writer.write(ctx, protocol.ControlMessage{Type: protocol.ControlUpgradeStatus, ProtocolVersion: protocol.Version, AgentVersion: r.Version, TargetVersion: message.TargetVersion, UpgradeStatus: status, ErrorCode: code})
		case protocol.ControlRefreshReport:
			go func(requestID string) {
				response := protocol.ControlMessage{Type: protocol.ControlRefreshResult, ProtocolVersion: protocol.Version, RequestID: requestID}
				if r.RefreshReport == nil {
					response.ErrorCode = "refresh_unsupported"
				} else {
					refreshCtx, refreshCancel := context.WithTimeout(ctx, 45*time.Second)
					defer refreshCancel()
					sampledAt, refreshErr := r.RefreshReport(refreshCtx)
					response.SentAt = sampledAt
					if refreshErr != nil {
						response.ErrorCode = "report_failed"
						if errors.Is(refreshErr, context.DeadlineExceeded) {
							response.ErrorCode = "refresh_timeout"
						}
					}
				}
				_ = writer.write(ctx, response)
			}(message.RequestID)
		case protocol.ControlServiceCommand:
			go r.serviceCommand(ctx, writer, message)
		}
	}
}

func (r Runner) sendInventory(ctx context.Context, writer *sender) error {
	if r.CollectInventory == nil {
		return nil
	}
	inventory, err := r.CollectInventory()
	if err != nil {
		return err
	}
	return writer.write(ctx, protocol.ControlMessage{Type: protocol.ControlInventory, ProtocolVersion: protocol.Version, AgentVersion: r.Version, SentAt: time.Now().UTC(), Inventory: &inventory})
}

func (r Runner) serviceCommand(ctx context.Context, writer *sender, message protocol.ControlMessage) {
	if message.RequestID == "" || message.Command == "" || message.ServiceID == "" {
		return
	}
	command, args := commandArgs(message.Command, message.ServiceID, message.Endpoint)
	if command == "" {
		_ = writer.write(ctx, protocol.ControlMessage{Type: protocol.ControlServiceResult, ProtocolVersion: protocol.Version, RequestID: message.RequestID, ErrorCode: "unsupported_command"})
		return
	}
	commandCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := exec.CommandContext(commandCtx, command, args...).CombinedOutput()
	response := protocol.ControlMessage{Type: protocol.ControlServiceResult, ProtocolVersion: protocol.Version, RequestID: message.RequestID, Output: string(output)}
	if err != nil {
		response.ErrorCode = "command_failed"
		if errors.Is(commandCtx.Err(), context.DeadlineExceeded) {
			response.ErrorCode = "command_timeout"
		}
	}
	_ = writer.write(ctx, response)
}

func commandArgs(command, serviceID string, endpoint *protocol.ServiceEndpoint) (string, []string) {
	if endpoint == nil {
		return "", nil
	}
	if endpoint.Type == "tcp" && endpoint.RuntimeRef != "" {
		unit := endpoint.RuntimeRef
		switch command {
		case "logs":
			return "journalctl", []string{"-u", unit, "--no-pager", "-n", "200"}
		case "start", "stop", "restart":
			return "systemctl", []string{command, unit}
		case "status", "diagnose":
			return "systemctl", []string{"is-active", unit}
		}
	}
	if endpoint.ContainerID == "" {
		return "", nil
	}
	switch command {
	case "logs":
		return "docker", []string{"logs", "--tail", "200", endpoint.ContainerID}
	case "start", "stop", "restart":
		return "docker", []string{command, endpoint.ContainerID}
	case "status":
		return "docker", []string{"inspect", "--format", "{{.State.Status}}", endpoint.ContainerID}
	case "diagnose":
		return "docker", []string{"inspect", "--format", "{{.State.Status}}", endpoint.ContainerID}
	case "tail":
		return "docker", []string{"logs", "--tail", strconv.Itoa(200), endpoint.ContainerID}
	default:
		return "", nil
	}
}

func (r Runner) reportUpgradeStatus(ctx context.Context, writer *sender) error {
	if r.Upgrades == nil {
		return nil
	}
	state, present, err := r.Upgrades.PendingStatus()
	if err != nil || !present {
		return err
	}
	message := protocol.ControlMessage{Type: protocol.ControlUpgradeStatus, ProtocolVersion: protocol.Version, AgentVersion: r.Version, TargetVersion: state.TargetVersion, UpgradeStatus: state.Status, ErrorCode: state.ErrorCode}
	if err := writer.write(ctx, message); err != nil {
		return err
	}
	if state.Status == "SUCCEEDED" || state.Status == "FAILED" {
		return r.Upgrades.ClearStatus()
	}
	return nil
}

func (s *sender) write(ctx context.Context, message protocol.ControlMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return wsjson.Write(writeCtx, s.connection, message)
}

func (r Runner) openTunnel(ctx context.Context, message protocol.ControlMessage) error {
	if message.SessionID == "" || len(message.Ticket) < 32 || message.Endpoint == nil {
		return errors.New("incomplete tunnel command")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	target, err := r.Dialer.Dial(dialCtx, *message.Endpoint)
	cancel()
	if err != nil {
		return err
	}
	defer target.Close()
	relayURL, err := websocketURL(r.BaseURL, message.RelayURL)
	if err != nil {
		return err
	}
	parsedBase, _ := url.Parse(r.BaseURL)
	parsedRelay, _ := url.Parse(relayURL)
	if message.GatewayOrigin != "" {
		relayURL, err = gateway.Endpoint(message.GatewayOrigin, gateway.RelayPath)
		if err != nil {
			return err
		}
		parsedRelay, _ = url.Parse(relayURL)
	} else if !strings.EqualFold(parsedBase.Host, parsedRelay.Host) {
		return errors.New("relay URL does not match the configured Controller")
	}
	query := parsedRelay.Query()
	query.Set("session_id", message.SessionID)
	parsedRelay.RawQuery = query.Encode()
	connection, err := gateway.Dial(ctx, parsedRelay.String(), message.Ticket)
	if err != nil {
		if r.selector != nil && ctx.Err() == nil {
			r.selector.ReportDialFailure(r.selected)
		}
		return fmt.Errorf("dial relay WebSocket: %w", err)
	}
	defer connection.Close(websocket.StatusNormalClosure, "target closed")
	connection.SetReadLimit(1 << 20)
	relay := websocket.NetConn(ctx, connection, websocket.MessageBinary)
	defer relay.Close()
	if message.WebTunnel {
		target = webTarget(target)
	}
	if message.StreamFIN && !message.WebTunnel {
		return gateway.CopyFIN(ctx, target, relay)
	}
	return copyBoth(target, relay)
}

// At this point both the target and the relay are already connected.
var errTransfer = errors.New("tunnel transfer failed")

func copyBoth(left, right net.Conn) error {
	results := make(chan error, 2)
	go func() { _, err := io.Copy(left, right); results <- err }()
	go func() { _, err := io.Copy(right, left); results <- err }()
	first := <-results
	_ = left.Close()
	_ = right.Close()
	<-results
	if first != nil && !errors.Is(first, net.ErrClosed) && !errors.Is(first, context.Canceled) {
		return fmt.Errorf("%w: %w", errTransfer, first)
	}
	return nil
}

func websocketURL(baseURL, path string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	reference, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	resolved := base.ResolveReference(reference)
	switch resolved.Scheme {
	case "https":
		resolved.Scheme = "wss"
	case "http":
		resolved.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", errors.New("unsupported relay URL scheme")
	}
	return resolved.String(), nil
}

func classifyTunnelError(err error) string {
	if errors.Is(err, errTransfer) {
		return "tunnel_failed"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "dial_timeout"
	}
	value := strings.ToLower(err.Error())
	switch {
	case strings.Contains(value, "not running"), strings.Contains(value, "no reachable"),
		strings.Contains(value, "container_not_running"), strings.Contains(value, "container_pid_unavailable"),
		strings.Contains(value, "container_changed"), strings.Contains(value, "docker_inspect_failed"):
		return "container_unavailable"
	case strings.Contains(value, "permission"), strings.Contains(value, "namespace_denied"):
		return "permission_denied"
	case strings.Contains(value, "refused"), strings.Contains(value, "connection_failed"):
		return "connection_refused"
	default:
		return "service_not_found"
	}
}

func (r Runner) pick(ctx context.Context, mode string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(r.BaseURL, "/")+"/api/v1/agent/gateways", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if mode == "auto" && (res.StatusCode == 404 || res.StatusCode == 405) {
		return "", nil
	}
	var list []gateway.Candidate
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&list) != nil {
		return "", errors.New("gateway discovery unavailable")
	}
	return r.selector.Pick(ctx, mode, list)
}
