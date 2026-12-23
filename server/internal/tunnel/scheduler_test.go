package tunnel

import (
	"testing"
	"time"
)

func TestMeshCapacityAndHistory(t *testing.T) {
	m := NewManager(time.Minute, Hooks{})
	m.GatewayLimit = func(g Gateway) int { return 1 }
	a := Gateway{ID: "a", Mesh: "lab", Zone: "r.lab.test"}
	b := Gateway{ID: "b", Mesh: "lab", Zone: "r.lab.test"}
	off := m.RegisterRoute("node", "b", false, nil, func() {})
	defer off()
	history := m.RouteChanges([]string{"node"})
	if len(history) != 1 || history[0].Gateway != "b" || len(m.RouteChanges([]string{"other"})) != 0 {
		t.Fatal("history scope")
	}
	for _, id := range []string{"a", "b"} {
		s := &Session{ingressID: id, agentID: id}
		m.countGateways(s, 1)
		if m.gatewayActive[id] != 1 {
			t.Fatal("counted local route twice")
		}
		_, err := m.Create(CreateInput{AgentChoice: "b", NodeID: "node", Gateway: &b, Ingress: &a})
		if err == nil || err.Error() != "gateway draining or saturated" {
			t.Fatal("missing capacity check", err)
		}
		m.countGateways(s, -1)
	}
	if _, err := m.Create(CreateInput{AgentChoice: "b", NodeID: "node", Gateway: &b, Ingress: &a}); err == nil {
		t.Error("missing origins should fail")
	}
	if m.gatewayActive["a"] != 0 || m.gatewayActive["b"] != 0 {
		t.Fatal("reservation leaked capacity")
	}
}
