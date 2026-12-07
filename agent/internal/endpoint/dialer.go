package endpoint

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/miaonex/noderivo/agent/internal/hostports"
	"github.com/miaonex/noderivo/agent/internal/netnsdial"
	"github.com/miaonex/noderivo/agent/internal/proxy"
	"github.com/miaonex/noderivo/internal/protocol"
)

type Dialer struct {
	DockerSocket    string
	NetNSSocket     string
	Timeout         time.Duration
	SocketAllowlist map[string]struct{}
}

func (d Dialer) Dial(ctx context.Context, endpoint protocol.ServiceEndpoint) (net.Conn, error) {
	if endpoint.Port < 1 || endpoint.Port > 65535 {
		return nil, errors.New("invalid service port")
	}
	switch endpoint.Type {
	case "docker":
		if endpoint.FallbackSocket != "" {
			if _, ok := d.SocketAllowlist[endpoint.FallbackSocket]; !ok {
				return nil, errors.New("Docker fallback socket is not allowed on this Agent")
			}
			return proxy.DialDockerWithFallback(ctx, d.DockerSocket, endpoint.ContainerID, endpoint.Port, endpoint.FallbackSocket)
		}
		if d.NetNSSocket != "" {
			return netnsdial.Dial(ctx, d.NetNSSocket, endpoint.ContainerID, endpoint.Port)
		}
		return proxy.DialDocker(ctx, d.DockerSocket, endpoint.ContainerID, endpoint.Port)
	case "tcp":
		ip := net.ParseIP(endpoint.Host)
		if ip == nil || !ip.IsLoopback() {
			return nil, errors.New("TCP service endpoint must be loopback")
		}
		if endpoint.HostSocketInode != "" && !hostports.HasSocket(endpoint.Port, endpoint.HostSocketInode, endpoint.Host) {
			return nil, errors.New("host TCP listener identity changed")
		}
		timeout := d.Timeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", net.JoinHostPort(endpoint.Host, strconv.Itoa(endpoint.Port)))
	default:
		return nil, errors.New("unsupported service endpoint")
	}
}
