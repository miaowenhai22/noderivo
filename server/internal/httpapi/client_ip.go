package httpapi

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type clientIPResolver struct {
	trusted []netip.Prefix
}

func newClientIPResolver(prefixes []netip.Prefix) clientIPResolver {
	trusted := make([]netip.Prefix, len(prefixes))
	copy(trusted, prefixes)
	return clientIPResolver{trusted: trusted}
}

func (r clientIPResolver) Resolve(request *http.Request) string {
	remote, ok := parseClientAddress(request.RemoteAddr)
	if !ok {
		return ""
	}
	if !r.isTrusted(remote) {
		return remote.String()
	}

	forwarded, ok := parseForwardedFor(request.Header.Values("X-Forwarded-For"))
	if !ok || len(forwarded) == 0 {
		return remote.String()
	}
	for index := len(forwarded) - 1; index >= 0; index-- {
		if !r.isTrusted(forwarded[index]) {
			return forwarded[index].String()
		}
	}
	return remote.String()
}

func (r clientIPResolver) isTrusted(address netip.Addr) bool {
	for _, prefix := range r.trusted {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func parseForwardedFor(values []string) ([]netip.Addr, bool) {
	var addresses []netip.Addr
	for _, value := range values {
		for _, field := range strings.Split(value, ",") {
			address, ok := parseClientAddress(field)
			if !ok {
				return nil, false
			}
			addresses = append(addresses, address)
		}
	}
	return addresses, true
}

func parseClientAddress(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return netip.Addr{}, false
	}
	if address, err := netip.ParseAddr(value); err == nil {
		return address.Unmap(), true
	}
	if addressPort, err := netip.ParseAddrPort(value); err == nil {
		return addressPort.Addr().Unmap(), true
	}
	host, _, err := net.SplitHostPort(value)
	if err != nil {
		return netip.Addr{}, false
	}
	address, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	return address.Unmap(), true
}
