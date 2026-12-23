//go:build linux

package control

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// A server using Nagle can wait for the ACK of a short header before
// sending the body. Linux resets QUICKACK during a long-lived connection,
// so request it after small reads, leaving bulk transfers alone.
type webTCPConn struct {
	net.Conn
	raw syscall.RawConn
}

func webTarget(c net.Conn) net.Conn {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return c
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return c
	}
	return &webTCPConn{Conn: c, raw: raw}
}

func (c *webTCPConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && n < 4096 && err == nil {
		// A kernel or sandbox may decline this performance hint.
		_ = c.raw.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_QUICKACK, 1) })
	}
	return n, err
}
