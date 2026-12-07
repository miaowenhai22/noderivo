package config

import "testing"

func TestParseTrustedProxyCIDRs(t *testing.T) {
	prefixes, err := parseTrustedProxyCIDRs("192.168.0.0/20, 2001:db8:100::/48")
	if err != nil || len(prefixes) != 2 || prefixes[0].String() != "192.168.0.0/20" || prefixes[1].String() != "2001:db8:100::/48" {
		t.Fatalf("prefixes = %#v, err = %v", prefixes, err)
	}
	if _, err := parseTrustedProxyCIDRs("private"); err == nil {
		t.Fatal("invalid CIDR was accepted")
	}
}
