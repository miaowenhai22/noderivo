//go:build !linux

package control

import "net"

func webTarget(c net.Conn) net.Conn { return c }
