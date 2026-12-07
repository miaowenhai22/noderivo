package store

import (
	"strings"
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestDockerEndpointEvidenceKeepsDeclaredFallbackAndPrefersListen(t *testing.T) {
	c := protocol.Container{Image: "custom:1", Ports: []protocol.Port{{Protocol: "tcp", ContainerPort: 8080}, {Protocol: "udp", ContainerPort: 5353}}, TCPEndpoints: []protocol.TCPEndpoint{{Port: 8080, Source: "listening", Address: "0.0.0.0"}, {Port: 9090, Source: "listening", Address: "127.0.0.1"}, {Port: 44261, Source: "listening", Address: "127.0.0.11"}}}
	got := endpointEvidence(c)
	if len(got) != 2 {
		t.Fatalf("endpoints=%+v", got)
	}
	byPort := map[int]dockerEndpoint{}
	for _, item := range got {
		byPort[item.port] = item
	}
	if byPort[8080].source != "listening" || !byPort[8080].declared || !byPort[8080].listening || byPort[9090].address != "127.0.0.1" {
		t.Fatalf("endpoints=%+v", got)
	}
	c.TCPEndpoints = nil
	got = endpointEvidence(c)
	if len(got) != 1 || got[0].source != "declared" {
		t.Fatalf("fallback=%+v", got)
	}
}

func TestDockerEndpointIdentityIsConservative(t *testing.T) {
	first := protocol.Container{ContainerID: strings.Repeat("a", 64), Name: "db-1", ComposeProject: "app", ComposeService: "db", ComposeNumber: "1"}
	second := protocol.Container{ContainerID: strings.Repeat("b", 64), Name: "db-2", ComposeProject: "app", ComposeService: "db", ComposeNumber: "2"}
	if endpointKey(first, 5432, 1) != endpointKey(second, 5432, 1) {
		t.Fatal("single Compose service lost stable identity")
	}
	if endpointKey(first, 5432, 2) == endpointKey(second, 5432, 2) {
		t.Fatal("Compose replicas merged")
	}
	first.ComposeProject, first.ComposeService = "", ""
	second.ComposeProject, second.ComposeService = "", ""
	if endpointKey(first, 5432, 0) == endpointKey(second, 5432, 0) {
		t.Fatal("standalone containers merged")
	}
}

func TestSwarmEndpointIdentityUsesServiceAndSlot(t *testing.T) {
	base := protocol.Container{ContainerID: strings.Repeat("a", 64), SwarmServiceID: strings.Repeat("s", 25), SwarmServiceName: "sample_nacos", SwarmTaskID: strings.Repeat("t", 25), SwarmTaskName: "sample_nacos.1." + strings.Repeat("t", 25)}
	first := endpointKey(base, 8848, 0)
	base.ContainerID = strings.Repeat("b", 64)
	base.SwarmTaskID = strings.Repeat("u", 25)
	base.SwarmTaskName = "sample_nacos.1." + base.SwarmTaskID
	if endpointKey(base, 8848, 0) != first {
		t.Fatal("replacement task changed Resource identity")
	}
	base.SwarmTaskName = "sample_nacos.2." + base.SwarmTaskID
	if endpointKey(base, 8848, 0) == first {
		t.Fatal("distinct replica slots merged")
	}
	base.SwarmTaskName = "sample_nacos.1.wrong-task"
	if got := endpointKey(base, 8848, 0); !strings.Contains(got, base.ContainerID) {
		t.Fatalf("inconsistent labels reused stable identity: %q", got)
	}
}

func TestTCPServiceHintIsOnlyACommonPortHint(t *testing.T) {
	if tcpServiceHint(6379) != "Redis" || tcpServiceHint(12345) != "" {
		t.Fatal("service hint mapping")
	}
}

func TestListenAddressPrefersReachableBinding(t *testing.T) {
	if !preferListenAddress("127.0.0.1", "0.0.0.0") || preferListenAddress("0.0.0.0", "127.0.0.1") {
		t.Fatal("wildcard listener preference")
	}
}
