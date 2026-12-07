package netnsdial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// Request names one Docker container and one port. The helper independently
// inspects Docker; this protocol has no PID, namespace path, IP, or command.
type Request struct {
	ContainerID string `json:"container_id"`
	Port        int    `json:"port"`
}

func Dial(ctx context.Context, socketPath, containerID string, port int) (net.Conn, error) {
	if socketPath == "" {
		return nil, errors.New("NetNS helper socket is not configured")
	}
	raw, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("connect NetNS helper: %w", err)
	}
	defer raw.Close()
	stopCancellation := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stopCancellation()
	conn, ok := raw.(*net.UnixConn)
	if !ok {
		return nil, errors.New("NetNS helper is not a Unix socket")
	}
	deadline := time.Now().Add(8 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if err := json.NewEncoder(conn).Encode(Request{ContainerID: containerID, Port: port}); err != nil {
		return nil, fmt.Errorf("send NetNS target: %w", err)
	}
	data := make([]byte, 256)
	oob := make([]byte, 128)
	n, oobn, flags, _, err := conn.ReadMsgUnix(data, oob)
	if err != nil {
		return nil, fmt.Errorf("receive NetNS connection: %w", err)
	}
	if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
		return nil, errors.New("NetNS helper returned a truncated response")
	}
	if n == 0 || data[0] != 'F' {
		return nil, fmt.Errorf("NetNS dial failed: %s", string(data[:n]))
	}
	messages, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, err
	}
	var descriptors []int
	for _, message := range messages {
		fds, parseErr := unix.ParseUnixRights(&message)
		if parseErr != nil {
			for _, fd := range descriptors {
				_ = unix.Close(fd)
			}
			return nil, parseErr
		}
		descriptors = append(descriptors, fds...)
	}
	if len(descriptors) != 1 {
		for _, fd := range descriptors {
			_ = unix.Close(fd)
		}
		return nil, errors.New("NetNS helper returned an invalid connection")
	}
	file := os.NewFile(uintptr(descriptors[0]), "netns-target-"+strconv.Itoa(port))
	upstream, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		return nil, fmt.Errorf("adopt NetNS connection: %w", err)
	}
	return upstream, nil
}
