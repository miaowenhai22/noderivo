//go:build linux

package collector

import (
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestPrimaryLocalAddressPrefersDefaultRouteAndIsDeterministic(t *testing.T) {
	interfaces := []protocol.NetworkInterface{
		{Name: "docker0", State: "up", Addresses: []protocol.NetworkAddress{{Address: "172.17.0.1", Prefix: 16, Family: "ipv4"}}},
		{Name: "eth0", State: "up", DefaultRoute: true, Addresses: []protocol.NetworkAddress{{Address: "2001:db8::2", Prefix: 64, Family: "ipv6"}, {Address: "172.16.1.20", Prefix: 24, Family: "ipv4"}}},
		{Name: "wg0", State: "up", Addresses: []protocol.NetworkAddress{{Address: "10.100.0.2", Prefix: 24, Family: "ipv4"}}},
	}
	got := primaryLocalAddress(interfaces)
	if got == nil || got.Address != "172.16.1.20" || got.Prefix != 24 {
		t.Fatalf("primaryLocalAddress = %#v", got)
	}
}

func TestPrimaryLocalAddressFallsBackFromLoopbackAndVirtual(t *testing.T) {
	interfaces := []protocol.NetworkInterface{
		{Name: "lo", State: "up", Addresses: []protocol.NetworkAddress{{Address: "127.0.0.1", Prefix: 8, Family: "ipv4"}}},
		{Name: "wg0", State: "up", Addresses: []protocol.NetworkAddress{{Address: "10.100.0.2", Prefix: 24, Family: "ipv4"}}},
		{Name: "ens3", State: "up", Addresses: []protocol.NetworkAddress{{Address: "10.0.1.8", Prefix: 24, Family: "ipv4"}}},
	}
	got := primaryLocalAddress(interfaces)
	if got == nil || got.Address != "10.0.1.8" {
		t.Fatalf("primaryLocalAddress = %#v", got)
	}
}

func TestUsableRouteFlagsRejectsKernelRejectDefault(t *testing.T) {
	if !usableRouteFlags("00000003") {
		t.Fatal("UP gateway route was rejected")
	}
	if usableRouteFlags("00200200") {
		t.Fatal("kernel reject route was accepted")
	}
	if usableRouteFlags("not-hex") {
		t.Fatal("invalid route flags were accepted")
	}
}
