//go:build linux

package netnsdial

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type dockerInspect struct {
	State struct {
		Running bool `json:"Running"`
		Pid     int  `json:"Pid"`
	} `json:"State"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress         string `json:"IPAddress"`
			GlobalIPv6Address string `json:"GlobalIPv6Address"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// ServeAccepted serves exactly one socket-activated request and exits. The
// accepted socket is local only; the peer must be the Agent service account.
func ServeAccepted(conn *net.UnixConn, dockerSocket string, agentUID uint32) error {
	defer conn.Close()
	if err := checkPeer(conn, agentUID); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	decoder := json.NewDecoder(io.LimitReader(conn, 256))
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return replyError(conn, "invalid_request")
	}
	if !validContainerID(request.ContainerID) || request.Port < 1 || request.Port > 65535 {
		return replyError(conn, "invalid_target")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	first, err := inspectContainer(ctx, dockerSocket, request.ContainerID)
	if err != nil {
		return replyError(conn, "docker_inspect_failed")
	}
	if !first.State.Running {
		return replyError(conn, "container_not_running")
	}
	if first.State.Pid < 2 {
		return replyError(conn, "container_pid_unavailable")
	}
	if first.HostConfig.NetworkMode == "host" || strings.HasPrefix(first.HostConfig.NetworkMode, "container:") {
		return replyError(conn, "unsupported_network")
	}
	namespace, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", first.State.Pid))
	if err != nil {
		return replyError(conn, "container_unavailable")
	}
	defer namespace.Close()
	address, err := listenerAddress(first.State.Pid, request.Port, first.NetworkSettings.Networks)
	if err != nil {
		return replyError(conn, "listener_unavailable")
	}
	// Pin the namespace first, then recheck the Docker identity. A replaced
	// task or reused PID cannot redirect this request to another container.
	second, err := inspectContainer(ctx, dockerSocket, request.ContainerID)
	if err != nil {
		return replyError(conn, "docker_inspect_failed")
	}
	if !second.State.Running || second.State.Pid != first.State.Pid {
		return replyError(conn, "container_changed")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Setns(int(namespace.Fd()), unix.CLONE_NEWNET); err != nil {
		return replyError(conn, "namespace_denied")
	}
	fd, err := connectListener(address, request.Port)
	if err != nil {
		return replyError(conn, "connection_failed")
	}
	defer unix.Close(fd)
	if _, _, err := conn.WriteMsgUnix([]byte("F"), unix.UnixRights(fd), nil); err != nil {
		return err
	}
	return nil
}

func replyError(conn *net.UnixConn, code string) error {
	_, _, err := conn.WriteMsgUnix([]byte("E "+code), nil, nil)
	return err
}

func checkPeer(conn *net.UnixConn, expected uint32) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var credential *unix.Ucred
	if err := raw.Control(func(fd uintptr) {
		credential, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	if credential == nil || credential.Uid != expected {
		return errors.New("NetNS helper peer is not the Agent service account")
	}
	return nil
}

func inspectContainer(ctx context.Context, dockerSocket, id string) (dockerInspect, error) {
	if dockerSocket == "" {
		dockerSocket = "/var/run/docker.sock"
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", dockerSocket)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+url.PathEscape(id)+"/json", nil)
	if err != nil {
		return dockerInspect{}, err
	}
	response, err := (&http.Client{Transport: transport, Timeout: 3 * time.Second}).Do(request)
	if err != nil {
		return dockerInspect{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return dockerInspect{}, fmt.Errorf("Docker inspect status %d", response.StatusCode)
	}
	var inspected dockerInspect
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&inspected); err != nil {
		return dockerInspect{}, err
	}
	return inspected, nil
}

func validContainerID(id string) bool {
	if len(id) < 12 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// listenerAddress preserves IPv6 wildcards for dual-stack dialing. A listener bound
// to a specific address must match exactly one current Docker attachment.
// This avoids the old alphabetical-network choice entirely.
func listenerAddress(pid, port int, networks map[string]struct {
	IPAddress         string `json:"IPAddress"`
	GlobalIPv6Address string `json:"GlobalIPv6Address"`
}) (net.IP, error) {
	attached := map[string]bool{}
	for _, item := range networks {
		for _, value := range []string{item.IPAddress, item.GlobalIPv6Address} {
			if ip := net.ParseIP(value); ip != nil && !ip.IsUnspecified() {
				attached[ip.String()] = true
			}
		}
	}
	var candidates []net.IP
	for _, kind := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, kind))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			parts := strings.SplitN(fields[1], ":", 2)
			if len(parts) != 2 {
				continue
			}
			value, err := strconv.ParseUint(parts[1], 16, 16)
			if err != nil || int(value) != port {
				continue
			}
			ip, err := procAddress(parts[0])
			if err != nil {
				continue
			}
			if ip.IsUnspecified() {
				if ip.To4() != nil {
					return net.IPv4(127, 0, 0, 1), nil
				}
				candidates = append(candidates, net.IPv6unspecified)
			} else if ip.IsLoopback() || attached[ip.String()] {
				candidates = append(candidates, ip)
			}
		}
	}
	if len(candidates) == 0 {
		return nil, errors.New("no approved listener address")
	}
	first := candidates[0]
	for _, value := range candidates[1:] {
		if !first.Equal(value) {
			return nil, errors.New("ambiguous listener addresses")
		}
	}
	return first, nil
}

func procAddress(raw string) (net.IP, error) {
	value, err := hex.DecodeString(raw)
	if err != nil || len(value) != 4 && len(value) != 16 {
		return nil, errors.New("invalid proc address")
	}
	for i := 0; i < len(value); i += 4 {
		value[i], value[i+3] = value[i+3], value[i]
		value[i+1], value[i+2] = value[i+2], value[i+1]
	}
	return net.IP(value), nil
}

// A dual-stack wildcard can accept IPv4 even when the namespace has no ::1.
func connectListener(address net.IP, port int) (int, error) {
	if address.Equal(net.IPv6unspecified) {
		fd, err := connectInNamespace(net.IPv6loopback, port)
		if err == nil {
			return fd, nil
		}
		address = net.IPv4(127, 0, 0, 1)
	}
	return connectInNamespace(address, port)
}

func connectInNamespace(address net.IP, port int) (int, error) {
	var family int
	var target unix.Sockaddr
	if ipv4 := address.To4(); ipv4 != nil {
		family = unix.AF_INET
		var value [4]byte
		copy(value[:], ipv4)
		target = &unix.SockaddrInet4{Port: port, Addr: value}
	} else {
		family = unix.AF_INET6
		var value [16]byte
		copy(value[:], address.To16())
		target = &unix.SockaddrInet6{Port: port, Addr: value}
	}
	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err = unix.Connect(fd, target); err != nil && err != unix.EINPROGRESS {
		_ = unix.Close(fd)
		return -1, err
	}
	if err == unix.EINPROGRESS {
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
		ready, pollErr := unix.Poll(poll, 3000)
		if pollErr != nil || ready == 0 {
			_ = unix.Close(fd)
			return -1, errors.New("NetNS TCP connect timed out")
		}
		code, socketErr := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
		if socketErr != nil || code != 0 {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("NetNS TCP connect failed: %d", code)
		}
	}
	return fd, nil
}
