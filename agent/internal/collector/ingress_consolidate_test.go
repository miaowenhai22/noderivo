package collector

import (
	"github.com/miaonex/noderivo/internal/protocol"
	"testing"
)

func TestIngressSameEndpointKeepsOneProblemIdentity(t *testing.T) {
	source := protocol.IngressSource{Source: "traefik", Instance: "container", Routes: []protocol.IngressRoute{
		{Key: "a", Source: "traefik", RouteID: "file#a", Hostname: "api.example.com", EntryPoint: "websecure", TLSEnabled: true, Domains: []string{"api.example.com"}, Listeners: []string{":8443"}},
		{Key: "b", Source: "traefik", RouteID: "labels#b", Hostname: "api.example.com", EntryPoint: "websecure", TLSEnabled: true, Domains: []string{"api.example.com"}, Listeners: []string{":8443"}},
	}}
	consolidateIngressRoutes(&source)
	if len(source.Routes) != 1 || source.Routes[0].RouteID != "file#a,labels#b" || source.Routes[0].Key == "a" {
		t.Fatalf("routes=%#v", source.Routes)
	}
}
