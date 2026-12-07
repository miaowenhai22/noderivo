package httpapi

import (
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestHostSocketTargetAndReportValidation(t *testing.T) {
	ref := "socket:68035275"
	service := domain.Service{Type: "tcp", Source: "host", RuntimeType: "systemd", RuntimeRef: &ref, EndpointType: "host", EndpointHost: "::1", EndpointPort: 8081}
	endpoint, err := relayEndpoint(service)
	if err != nil || endpoint.Host != "::1" || endpoint.Port != 8081 || endpoint.HostSocketInode != "68035275" || endpoint.RuntimeRef != "" {
		t.Fatalf("host socket target: %+v, %v", endpoint, err)
	}
	module := protocol.ServicesModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.ServicesSnapshot{HostTCPComplete: true, HostTCP: []protocol.HostTCPEndpoint{{Address: "::", Port: 8081, Inode: "68035275"}}}}
	if !validServicesModule(module) { t.Fatal("valid host report rejected") }
	module.Data.HostTCP[0].Address = "169.254.169.254"
	if validServicesModule(module) { t.Fatal("non-loopback target accepted") }
	module.Data.HostTCP[0].Address = "::"
	module.Data.HostTCPComplete = false
	if validServicesModule(module) { t.Fatal("partial scan accepted") }
}
