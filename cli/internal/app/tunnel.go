package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Tunnel interface {
	Done() <-chan error
	Stop() error
	ErrorOutput() string
	LocalPort() int
}

type TunnelTransport interface {
	Start(context.Context, ConnectPlan, int) (Tunnel, error)
}

type SSHTransport struct {
	Binary string
}

type SSHAgentTransport struct {
	Binary string
}

type sshAgentTunnel struct {
	cancel    context.CancelFunc
	listener  net.Listener
	done      chan error
	wait      sync.WaitGroup
	mu        sync.Mutex
	lastErr   string
	localPort int
}

type sshTunnel struct {
	cancel    context.CancelFunc
	cmd       *exec.Cmd
	done      chan error
	stderr    *bytes.Buffer
	localPort int
}

func (s SSHTransport) Start(parent context.Context, plan ConnectPlan, localPort int) (Tunnel, error) {
	binary := s.Binary
	if binary == "" {
		binary = "ssh"
	}
	if plan.Transport.Type != "ssh" || plan.Transport.HostAlias == "" {
		return nil, errors.New("connect plan does not contain an SSH target")
	}
	targetIP := net.ParseIP(plan.Target.Host)
	if targetIP == nil || !targetIP.IsLoopback() || plan.Target.Port < 1 || plan.Target.Port > 65535 || localPort < 1 || localPort > 65535 {
		return nil, errors.New("connect plan contains an invalid target")
	}
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, binary, sshArguments(plan, localPort)...)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start OpenSSH: %w", err)
	}
	tunnel := &sshTunnel{cancel: cancel, cmd: cmd, done: make(chan error, 1), stderr: stderr, localPort: localPort}
	go func() {
		tunnel.done <- cmd.Wait()
		close(tunnel.done)
	}()
	return tunnel, nil
}

func sshArguments(plan ConnectPlan, localPort int) []string {
	forward := net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)) + ":" + net.JoinHostPort(plan.Target.Host, strconv.Itoa(plan.Target.Port))
	return []string{"-N", "-T", "-o", "ExitOnForwardFailure=yes", "-L", forward, plan.Transport.HostAlias}
}

func (t *sshTunnel) Done() <-chan error { return t.done }
func (t *sshTunnel) LocalPort() int     { return t.localPort }

func (t *sshTunnel) Stop() error {
	t.cancel()
	select {
	case <-t.done:
		return nil
	case <-time.After(3 * time.Second):
		if t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
		select {
		case <-t.done:
			return nil
		case <-time.After(time.Second):
			return errors.New("OpenSSH process did not exit")
		}
	}
}

func (t *sshTunnel) ErrorOutput() string {
	return strings.TrimSpace(t.stderr.String())
}

func (s SSHAgentTransport) Start(parent context.Context, plan ConnectPlan, localPort int) (Tunnel, error) {
	binary := s.Binary
	if binary == "" {
		binary = "ssh"
	}
	if err := validateSSHAgentPlan(plan, localPort); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	checkArgs := sshAgentArguments(plan, true)
	check := exec.CommandContext(ctx, binary, checkArgs...)
	if output, err := check.CombinedOutput(); err != nil {
		cancel()
		detail := strings.TrimSpace(string(output))
		if detail != "" {
			return nil, fmt.Errorf("Noderivo Agent cannot reach the service: %s", detail)
		}
		return nil, fmt.Errorf("Noderivo Agent connection check failed: %w", err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("listen on local tunnel port: %w", err)
	}
	tunnel := &sshAgentTunnel{cancel: cancel, listener: listener, done: make(chan error, 1), localPort: localPort}
	go tunnel.serve(ctx, binary, plan)
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	return tunnel, nil
}

func validateSSHAgentPlan(plan ConnectPlan, localPort int) error {
	if plan.Transport.Type != "ssh-agent" || !validSSHHost(plan.Transport.HostAlias) {
		return errors.New("connect plan does not contain a valid SSH Agent target")
	}
	if plan.Transport.AgentPath != "/usr/local/bin/noderivo-agent" || !validHexID(plan.Transport.ContainerID) {
		return errors.New("connect plan contains an invalid Noderivo Agent command")
	}
	if plan.Target.Port < 1 || plan.Target.Port > 65535 || localPort < 1 || localPort > 65535 {
		return errors.New("connect plan contains an invalid target port")
	}
	return nil
}

func validSSHHost(value string) bool {
	if value == "" || len(value) > 255 || strings.HasPrefix(value, "-") {
		return false
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || strings.ContainsRune("._:@%-", character)) {
			return false
		}
	}
	return true
}

func validHexID(value string) bool {
	if len(value) < 12 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if !((character >= '0' && character <= '9') || (character >= 'a' && character <= 'f') || (character >= 'A' && character <= 'F')) {
			return false
		}
	}
	return true
}

func sshAgentArguments(plan ConnectPlan, check bool) []string {
	arguments := []string{"-T", "-o", "ExitOnForwardFailure=yes", plan.Transport.HostAlias, plan.Transport.AgentPath, "proxy", "--container", plan.Transport.ContainerID, "--port", strconv.Itoa(plan.Target.Port)}
	if check {
		arguments = append(arguments, "--check")
	}
	return arguments
}

func (t *sshAgentTunnel) serve(ctx context.Context, binary string, plan ConnectPlan) {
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
		go t.forward(ctx, binary, plan, connection)
	}
}

func (t *sshAgentTunnel) forward(ctx context.Context, binary string, plan ConnectPlan, connection net.Conn) {
	defer t.wait.Done()
	defer connection.Close()
	cmd := exec.CommandContext(ctx, binary, sshAgentArguments(plan, false)...)
	cmd.Stdin = connection
	cmd.Stdout = connection
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil && ctx.Err() == nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		t.mu.Lock()
		t.lastErr = detail
		t.mu.Unlock()
	}
}

func (t *sshAgentTunnel) Done() <-chan error { return t.done }
func (t *sshAgentTunnel) LocalPort() int     { return t.localPort }

func (t *sshAgentTunnel) Stop() error {
	t.cancel()
	_ = t.listener.Close()
	select {
	case <-t.done:
		return nil
	case <-time.After(4 * time.Second):
		return errors.New("Noderivo Agent tunnel did not stop")
	}
}

func (t *sshAgentTunnel) ErrorOutput() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastErr
}

func chooseLocalPort(preferred int) (int, error) {
	if preferred < 1 || preferred > 65535 {
		preferred = 49152
	}
	for port, attempts := preferred, 0; port <= 65535 && attempts < 100; port, attempts = port+1, attempts+1 {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		_ = listener.Close()
		return port, nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find local port: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port, nil
}

func waitUntilListening(tunnel Tunnel, port int, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for {
		select {
		case err := <-tunnel.Done():
			if detail := tunnel.ErrorOutput(); detail != "" {
				return fmt.Errorf("OpenSSH exited before the tunnel became active: %s", detail)
			}
			if err == nil {
				return errors.New("OpenSSH exited before the tunnel became active")
			}
			return fmt.Errorf("OpenSSH exited before the tunnel became active: %w", err)
		case <-ticker.C:
			connection, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
			if err == nil {
				_ = connection.Close()
				return nil
			}
		case <-deadline.C:
			return errors.New("timed out waiting for the local SSH forward")
		}
	}
}
