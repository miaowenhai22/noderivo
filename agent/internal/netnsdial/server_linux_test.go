//go:build linux

package netnsdial

import (
	"net"
	"os"
	"testing"
)

func TestListenerAddressUsesCurrentListener(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	address, err := listenerAddress(os.Getpid(), port, nil)
	if err != nil || !address.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("address=%v error=%v", address, err)
	}
	if _, err := listenerAddress(os.Getpid(), 0, nil); err == nil {
		t.Fatal("unobserved port was accepted")
	}
}

func TestContainerIDCannotNamePIDOrPath(t *testing.T) {
	for _, value := range []string{"", "123", "/proc/1/ns/net", "0123456789ag"} {
		if validContainerID(value) {
			t.Fatalf("accepted %q", value)
		}
	}
	if !validContainerID("0123456789abcdef") {
		t.Fatal("valid ID rejected")
	}
}
