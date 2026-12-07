//go:build !linux

package hostports

import "github.com/miaonex/noderivo/internal/protocol"

func Scan() ([]protocol.HostTCPEndpoint, error) { return nil, nil }
func HasSocket(int, string, string) bool        { return false }
func Target(string) string                      { return "" }
