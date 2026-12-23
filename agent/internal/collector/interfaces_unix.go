//go:build linux || darwin

package collector

import (
	"net"
	"sort"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

func collectNetworkInterfaces(defaultRoutes map[string]bool) ([]protocol.NetworkInterface, error) {
	items, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	result := make([]protocol.NetworkInterface, 0, len(items))
	for _, item := range items {
		addresses, addressErr := item.Addrs()
		if addressErr != nil {
			continue
		}
		entry := protocol.NetworkInterface{Name: item.Name, State: "down", DefaultRoute: defaultRoutes[item.Name], Addresses: []protocol.NetworkAddress{}}
		if item.Flags&net.FlagUp != 0 {
			entry.State = "up"
		}
		for _, raw := range addresses {
			ip, network, parseErr := net.ParseCIDR(raw.String())
			if parseErr != nil {
				continue
			}
			prefix, _ := network.Mask.Size()
			family := "ipv6"
			if ip.To4() != nil {
				family = "ipv4"
				ip = ip.To4()
			}
			entry.Addresses = append(entry.Addresses, protocol.NetworkAddress{Address: ip.String(), Prefix: prefix, Family: family})
		}
		sort.Slice(entry.Addresses, func(i, j int) bool {
			if entry.Addresses[i].Family != entry.Addresses[j].Family {
				return entry.Addresses[i].Family < entry.Addresses[j].Family
			}
			if entry.Addresses[i].Address != entry.Addresses[j].Address {
				return entry.Addresses[i].Address < entry.Addresses[j].Address
			}
			return entry.Addresses[i].Prefix < entry.Addresses[j].Prefix
		})
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func primaryLocalAddress(interfaces []protocol.NetworkInterface) *protocol.NetworkAddress {
	type candidate struct {
		address protocol.NetworkAddress
		rank    int
		name    string
	}
	candidates := []candidate{}
	for _, item := range interfaces {
		virtual := hasAnyPrefix(item.Name, "docker", "br-", "veth", "virbr", "tun", "tap", "wg", "cni", "flannel")
		for _, address := range item.Addresses {
			ip := net.ParseIP(address.Address)
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			rank := 0
			if !item.DefaultRoute {
				rank += 100
			}
			if address.Family != "ipv4" {
				rank += 10
			}
			if ip.IsLinkLocalUnicast() {
				rank += 20
			}
			if virtual {
				rank += 5
			}
			candidates = append(candidates, candidate{address: address, rank: rank, name: item.Name})
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank < candidates[j].rank
		}
		if candidates[i].name != candidates[j].name {
			return candidates[i].name < candidates[j].name
		}
		return candidates[i].address.Address < candidates[j].address.Address
	})
	value := candidates[0].address
	return &value
}

func hasAnyPrefix(value string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}
