package httpapi

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientIPResolver(t *testing.T) {
	trusted := []netip.Prefix{
		netip.MustParsePrefix("192.168.0.0/20"),
		netip.MustParsePrefix("2001:db8:100::/48"),
	}
	resolver := newClientIPResolver(trusted)
	tests := []struct {
		name       string
		remoteAddr string
		xff        []string
		xRealIP    string
		want       string
	}{
		{name: "trusted proxy public client", remoteAddr: "192.168.0.3:43122", xff: []string{"198.51.100.42"}, want: "198.51.100.42"},
		{name: "untrusted public peer ignores forged headers", remoteAddr: "203.0.113.10:43122", xff: []string{"8.8.8.8"}, xRealIP: "1.1.1.1", want: "203.0.113.10"},
		{name: "untrusted 10 private peer ignores forged headers", remoteAddr: "10.20.30.40:43122", xff: []string{"8.8.8.8"}, xRealIP: "1.1.1.1", want: "10.20.30.40"},
		{name: "untrusted 172 private peer ignores forged headers", remoteAddr: "172.20.30.40:43122", xff: []string{"8.8.8.8"}, xRealIP: "1.1.1.1", want: "172.20.30.40"},
		{name: "untrusted 192 private peer ignores forged headers", remoteAddr: "192.168.96.2:43122", xff: []string{"8.8.8.8"}, xRealIP: "1.1.1.1", want: "192.168.96.2"},
		{name: "trusted chain strips trusted proxies from right", remoteAddr: "192.168.0.3:43122", xff: []string{"198.51.100.20, 192.168.0.8, 192.168.0.9"}, want: "198.51.100.20"},
		{name: "nearest untrusted hop is evidence", remoteAddr: "192.168.0.3:43122", xff: []string{"198.51.100.20, 203.0.113.30, 192.168.0.9"}, want: "203.0.113.30"},
		{name: "invalid forwarded chain safely falls back", remoteAddr: "192.168.0.3:43122", xff: []string{"198.51.100.42, definitely-not-an-ip"}, want: "192.168.0.3"},
		{name: "production bug x real ip cannot override xff", remoteAddr: "192.168.0.3:43122", xff: []string{"198.51.100.42"}, xRealIP: "192.168.96.2", want: "198.51.100.42"},
		{name: "ipv6 public client", remoteAddr: "[2001:db8:100::3]:43122", xff: []string{"[2001:4860:4860::8888]:443"}, want: "2001:4860:4860::8888"},
		{name: "multiple header lines preserve chain order", remoteAddr: "192.168.0.3:43122", xff: []string{"198.51.100.20", "192.168.0.9"}, want: "198.51.100.20"},
		{name: "whitespace and ipv4 port", remoteAddr: "192.168.0.3:43122", xff: []string{" 198.51.100.20:8443 , 192.168.0.9 "}, want: "198.51.100.20"},
		{name: "empty forwarded header falls back", remoteAddr: "192.168.0.3:43122", xff: []string{""}, want: "192.168.0.3"},
		{name: "all forwarded entries trusted falls back", remoteAddr: "192.168.0.3:43122", xff: []string{"192.168.0.8, 192.168.0.9"}, want: "192.168.0.3"},
		{name: "bare direct ipv6", remoteAddr: "2001:db8:200::10", xff: []string{"2001:4860:4860::8888"}, want: "2001:db8:200::10"},
		{name: "malformed remote address", remoteAddr: "not-an-address", xff: []string{"8.8.8.8"}, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "http://controller/api/v1/agent/control", nil)
			request.RemoteAddr = test.remoteAddr
			for _, value := range test.xff {
				request.Header.Add("X-Forwarded-For", value)
			}
			if test.xRealIP != "" {
				request.Header.Set("X-Real-IP", test.xRealIP)
			}
			if got := resolver.Resolve(request); got != test.want {
				t.Fatalf("Resolve() = %q, want %q", got, test.want)
			}
		})
	}
}
