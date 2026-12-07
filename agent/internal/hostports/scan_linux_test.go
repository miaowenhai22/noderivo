//go:build linux

package hostports

import (
	"net"
	"os"
	"strconv"
	"testing"
)

func TestProcAddressAndSocketIdentity(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		ipv6 bool
		want string
	}{
		{"0100007F", false, "127.0.0.1"},
		{"00000000", false, "0.0.0.0"},
		{"00000000000000000000000001000000", true, "::1"},
		{"00000000000000000000000000000000", true, "::"},
	} {
		ip, err := parseProcIP(tc.raw, tc.ipv6)
		if err != nil || ip.String() != tc.want {
			t.Fatalf("%s => %v, %v; want %s", tc.raw, ip, err, tc.want)
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	items, err := Scan()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Port == port && item.Address == "127.0.0.1" {
			if !HasSocket(port, item.Inode, "127.0.0.1") || HasSocket(port, "0", "127.0.0.1") || HasSocket(port, item.Inode, "::1") {
				t.Fatal("socket identity validation failed")
			}
			return
		}
	}
	t.Fatal("listener missing from host scan")
}

func TestConfiguredHostListener(t *testing.T) {
	value := os.Getenv("NODERIVO_TEST_HOST_PORT")
	if value == "" {
		t.Skip("set NODERIVO_TEST_HOST_PORT for a live listener")
	}
	port, err := strconv.Atoi(value)
	if err != nil {
		t.Fatal(err)
	}
	items, err := Scan()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Port == port && Target(item.Address) != "" && HasSocket(port, item.Inode, Target(item.Address)) {
			return
		}
	}
	t.Fatalf("host listener %d absent or not reachable through loopback", port)
}
