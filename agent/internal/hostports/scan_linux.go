//go:build linux

package hostports

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

const maxEndpoints = 256

// Scan reports only host listeners reachable through loopback. A socket inode
// is the identity of this particular listener, not merely its reusable port.
func Scan() ([]protocol.HostTCPEndpoint, error) {
	var out []protocol.HostTCPEndpoint
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		entries, err := scanFile(path, strings.HasSuffix(path, "6"))
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	if len(out) > maxEndpoints {
		return nil, fmt.Errorf("host TCP listener limit exceeded")
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		return out[i].Inode < out[j].Inode
	})
	return out, nil
}

func HasSocket(port int, inode, target string) bool {
	if inode == "" || (target != "127.0.0.1" && target != "::1") {
		return false
	}
	items, err := Scan()
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.Port == port && item.Inode == inode && Target(item.Address) == target {
			return true
		}
	}
	return false
}

func Target(address string) string {
	ip := net.ParseIP(address)
	if ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified()) {
		return ""
	}
	if ip.To4() != nil {
		return "127.0.0.1"
	}
	return "::1"
}

func scanFile(path string, ipv6 bool) ([]protocol.HostTCPEndpoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var result []protocol.HostTCPEndpoint
	scanner := bufio.NewScanner(f)
	if !scanner.Scan() {
		return nil, fmt.Errorf("empty %s", path)
	}
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 {
			return nil, fmt.Errorf("invalid listener row in %s", path)
		}
		if fields[3] != "0A" {
			continue
		}
		address, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			return nil, fmt.Errorf("invalid address in %s", path)
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil || port == 0 {
			return nil, fmt.Errorf("invalid port in %s", path)
		}
		ip, err := parseProcIP(address, ipv6)
		if err != nil {
			return nil, err
		}
		if Target(ip.String()) == "" {
			continue
		}
		inode := fields[9]
		if inode == "0" {
			continue
		}
		if _, err := strconv.ParseUint(inode, 10, 64); err != nil {
			return nil, err
		}
		result = append(result, protocol.HostTCPEndpoint{Address: ip.String(), Port: int(port), Inode: inode})
	}
	return result, scanner.Err()
}

func parseProcIP(value string, ipv6 bool) (net.IP, error) {
	length := 8
	if ipv6 {
		length = 32
	}
	if len(value) != length {
		return nil, fmt.Errorf("invalid proc IP length")
	}
	bytes, err := hex.DecodeString(value)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(bytes); i += 4 {
		bytes[i], bytes[i+3] = bytes[i+3], bytes[i]
		bytes[i+1], bytes[i+2] = bytes[i+2], bytes[i+1]
	}
	return net.IP(bytes), nil
}
