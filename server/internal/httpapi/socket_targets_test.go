package httpapi

import (
	"testing"

	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestSocketTargetIsExactServiceNodeAndPort(t *testing.T) {
	a := &API{}
	serviceID := "c0356d34-2661-43cd-8c98-1ebffdc66691"
	nodeID := "9f997bc3-4c33-489b-b2eb-94bbce5e1278"
	if err := a.SetSocketTargetsJSON(`[{"resource_id":"` + serviceID + `","service_id":"` + serviceID + `","node_id":"` + nodeID + `","port":8848,"path":"/run/noderivo/nacos.sock","start_path":"/nacos/"}]`); err != nil {
		t.Fatal(err)
	}
	service := domain.Service{ID: serviceID, NodeID: nodeID, Type: "tcp", EndpointType: "docker", RuntimeType: "docker", RuntimeRef: stringPtr("aaaaaaaaaaaa"), EndpointPort: 8848}
	endpoint, err := a.relayEndpoint(service, "")
	if err != nil || endpoint.FallbackSocket != "/run/noderivo/nacos.sock" {
		t.Fatalf("expected exact target binding, got %+v, %v", endpoint, err)
	}
	if got := a.resourceStartPath(service, serviceID); got != "/nacos/" {
		t.Fatalf("wrong start path: %q", got)
	}
	endpoint, err = a.relayEndpoint(service, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if err != nil || endpoint.FallbackSocket != "" {
		t.Fatalf("wrong Resource inherited socket: %+v, %v", endpoint, err)
	}
	if got := a.resourceStartPath(service, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"); got != "/" {
		t.Fatalf("wrong Resource inherited start path: %q", got)
	}
	service.NodeID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	endpoint, err = a.relayEndpoint(service, "")
	if err != nil || endpoint.FallbackSocket != "" {
		t.Fatalf("wrong Node inherited socket: %+v, %v", endpoint, err)
	}
	service.NodeID = nodeID
	service.EndpointPort = 8849
	endpoint, err = a.relayEndpoint(service, "")
	if err != nil || endpoint.FallbackSocket != "" {
		t.Fatalf("wrong port inherited socket: %+v, %v", endpoint, err)
	}
}

func TestSocketTargetsRejectUnsafeConfiguration(t *testing.T) {
	for _, raw := range []string{
		`[{"resource_id":"bad","service_id":"bad","node_id":"bad","port":8848,"path":"/tmp/x.sock"}]`,
		`[{"resource_id":"c0356d34-2661-43cd-8c98-1ebffdc66691","service_id":"c0356d34-2661-43cd-8c98-1ebffdc66691","node_id":"9f997bc3-4c33-489b-b2eb-94bbce5e1278","port":8848,"path":"/tmp/../x.sock"}]`,
		`[{"resource_id":"c0356d34-2661-43cd-8c98-1ebffdc66691","service_id":"c0356d34-2661-43cd-8c98-1ebffdc66691","node_id":"9f997bc3-4c33-489b-b2eb-94bbce5e1278","port":8848,"path":"relative.sock"}]`,
		`[{"resource_id":"c0356d34-2661-43cd-8c98-1ebffdc66691","service_id":"c0356d34-2661-43cd-8c98-1ebffdc66691","node_id":"9f997bc3-4c33-489b-b2eb-94bbce5e1278","port":8848,"path":"/tmp/x.sock","start_path":"/../admin"}]`,
	} {
		if err := (&API{}).SetSocketTargetsJSON(raw); err == nil {
			t.Fatalf("accepted unsafe target: %s", raw)
		}
	}
}

func TestResourceDialDiagnosticRequiresExactSocketBinding(t *testing.T) {
	a := &API{}
	resourceID := "c0356d34-2661-43cd-8c98-1ebffdc66691"
	nodeID := "9f997bc3-4c33-489b-b2eb-94bbce5e1278"
	if err := a.SetSocketTargetsJSON(`[{"resource_id":"` + resourceID + `","service_id":"` + resourceID + `","node_id":"` + nodeID + `","port":8848,"path":"/run/noderivo/nacos.sock"}]`); err != nil {
		t.Fatal(err)
	}
	component := domain.Component{ID: resourceID, Kind: "tcp", Placements: []domain.ComponentPlacement{{EndpointType: "docker", LegacyServiceID: resourceID, NodeID: nodeID, EndpointPort: 8848}}}
	a.presentResource(&component)
	if got := component.Placements[0].DialStrategy; got != "docker_ip_socket_fallback" {
		t.Fatalf("approved socket diagnostic = %q", got)
	}
	component.ID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	a.presentResource(&component)
	if got := component.Placements[0].DialStrategy; got != "docker_ip" {
		t.Fatalf("unrelated Resource inherited socket diagnostic: %q", got)
	}
}
