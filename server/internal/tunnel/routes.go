package tunnel

import "time"

// Client-reported telemetry is never used for admission or authorization.
type SelectionInfo struct {
	Reason  string `json:"reason,omitempty"`
	ProbeMS int    `json:"probe_ms"`
}
type AgentRoute struct {
	SelectionInfo
	Gateway string    `json:"gateway"`
	Since   time.Time `json:"since"`
}
type ActiveRoute struct {
	Node      string `json:"node"`
	Ingress   string `json:"ingress"`
	Target    string `json:"target"`
	Operation string `json:"operation"`
	Status    string `json:"status"`
	Up        int64  `json:"up"`
	Down      int64  `json:"down"`
}

// Routes exposes only nodes already selected by the Workspace store. Only
// owners may inspect other users' active routes. No bearer or session IDs.
func (m *Manager) Routes(workspace, user string, owner bool, nodes []string) (map[string]AgentRoute, []ActiveRoute) {
	agents := map[string]AgentRoute{}
	routes := []ActiveRoute{}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range nodes {
		if c := m.agents[id]; c != nil {
			agents[id] = AgentRoute{c.selection, c.choice, c.since}
		}
	}
	for _, s := range m.sessions {
		if s.WorkspaceID != workspace || (!owner && user != s.UserID) || terminal(s.Status) || s.ingressID == "" {
			continue
		}
		routes = append(routes, ActiveRoute{s.NodeID, s.ingressID, s.agentID, s.operation, s.Status, s.bytesUp.Load(), s.bytesDown.Load()})
	}
	return agents, routes
}

type RouteChange struct {
	Node    string    `json:"node"`
	Gateway string    `json:"gateway"`
	Since   time.Time `json:"since"`
	SelectionInfo
}

func (m *Manager) RouteChanges(ids []string) []RouteChange {
	allowed := map[string]bool{}
	for _, id := range ids {
		allowed[id] = true
	}
	out := []RouteChange{}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.changes) - 1; i >= 0 && len(out) < 20; i-- {
		if allowed[m.changes[i].Node] {
			out = append(out, m.changes[i])
		}
	}
	return out
}
