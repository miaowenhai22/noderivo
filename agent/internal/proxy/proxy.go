package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"time"
)

type containerInspect struct {
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// Run connects standard input/output to a port in one specific running Docker
// container. The destination IP is always obtained from Docker; callers cannot
// turn the command into an arbitrary TCP proxy.
func Run(ctx context.Context, socket, containerID string, port int, checkOnly bool, input io.Reader, output io.Writer) error {
	connection, err := DialDocker(ctx, socket, containerID, port)
	if err != nil {
		return err
	}
	defer connection.Close()
	if checkOnly {
		return nil
	}
	return stream(ctx, connection, input, output)
}

func DialDocker(ctx context.Context, socket, containerID string, port int) (net.Conn, error) {
	return dialDocker(ctx, socket, containerID, port, "")
}

// DialDockerWithFallback verifies the live Docker container before trying its
// inspected IP and a separately approved local Unix socket. The fallback is
// never used for a missing or stopped container.
func DialDockerWithFallback(ctx context.Context, socket, containerID string, port int, fallback string) (net.Conn, error) {
	if fallback == "" {
		return nil, errors.New("missing Docker fallback socket")
	}
	return dialDocker(ctx, socket, containerID, port, fallback)
}

func dialDocker(ctx context.Context, socket, containerID string, port int, fallback string) (net.Conn, error) {
	if !validContainerID(containerID) {
		return nil, errors.New("container must be a 12 to 128 character hexadecimal ID")
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("port must be between 1 and 65535")
	}
	if socket == "" {
		socket = "/var/run/docker.sock"
	}

	transport := &http.Transport{DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(dialCtx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	var inspected containerInspect
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+url.PathEscape(containerID)+"/json", nil)
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("inspect Docker container: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("inspect Docker container: Docker returned status %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(&inspected); err != nil {
		return nil, fmt.Errorf("decode Docker container: %w", err)
	}
	if !inspected.State.Running {
		return nil, errors.New("Docker container is not running")
	}
	ip, err := selectContainerIP(inspected.NetworkSettings.Networks)
	if err != nil {
		return nil, err
	}

	connectTimeout := 8 * time.Second
	if fallback != "" {
		connectTimeout = 900 * time.Millisecond
	}
	connection, err := (&net.Dialer{Timeout: connectTimeout}).DialContext(ctx, "tcp", net.JoinHostPort(ip, fmt.Sprint(port)))
	if err != nil {
		if fallback == "" || ctx.Err() != nil {
			return nil, fmt.Errorf("connect to container service: %w", err)
		}
		connection, fallbackErr := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", fallback)
		if fallbackErr != nil {
			return nil, fmt.Errorf("container IP and approved socket unavailable: %w", fallbackErr)
		}
		return connection, nil
	}
	return connection, nil
}

func stream(ctx context.Context, connection net.Conn, input io.Reader, output io.Writer) error {
	streamContext, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-streamContext.Done()
		_ = connection.Close()
	}()
	tcp, _ := connection.(*net.TCPConn)

	type copyResult struct {
		direction string
		err       error
	}
	done := make(chan copyResult, 2)
	go func() {
		_, copyErr := io.Copy(connection, input)
		if tcp != nil {
			_ = tcp.CloseWrite()
		}
		done <- copyResult{direction: "write", err: copyErr}
	}()
	go func() {
		_, copyErr := io.Copy(output, connection)
		done <- copyResult{direction: "read", err: copyErr}
	}()
	first := <-done
	// EOF from the client only half-closes the upstream write side. Keep the
	// read side alive so protocols can return their final response. When the
	// upstream read side finishes first, close the socket to release a client
	// goroutine that may still be waiting for input.
	if first.direction == "read" {
		_ = connection.Close()
	}
	second := <-done
	for _, result := range []copyResult{first, second} {
		if result.err != nil && !errors.Is(result.err, net.ErrClosed) && ctx.Err() == nil {
			return fmt.Errorf("%s container service: %w", result.direction, result.err)
		}
	}
	return nil
}

func selectContainerIP(networks map[string]struct {
	IPAddress string `json:"IPAddress"`
}) (string, error) {
	names := make([]string, 0, len(networks))
	for name := range networks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ip := net.ParseIP(networks[name].IPAddress)
		if ip != nil && !ip.IsUnspecified() {
			return ip.String(), nil
		}
	}
	return "", errors.New("Docker container has no reachable network address")
}

func validContainerID(value string) bool {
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
