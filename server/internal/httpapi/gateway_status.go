package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

type gatewayStatus struct {
	gatewayPolicy
	Active     int               `json:"active,omitempty"`
	Load       int               `json:"load"`
	PeerMS     map[string]int    `json:"peer_ms,omitempty"`
	Diagnostic string            `json:"diagnostic,omitempty"`
	ID         string            `json:"id"`
	Region     string            `json:"region"`
	Origin     string            `json:"origin"`
	Ingress    bool              `json:"ingress"`
	Agent      bool              `json:"agent"`
	Online     bool              `json:"online"`
	Peers      map[string]bool   `json:"peers"`
	Addresses  map[string]string `json:"addresses,omitempty"`
}

func (a *API) meshStatus(ctx context.Context, user domain.User) any {
	available := a.availableGateways(user.WorkspaceID)
	list := []tunnel.Gateway{}
	for _, g := range available {
		if g.Mesh != "" {
			list = append(list, g)
		}
	}
	if len(list) == 0 {
		return nil
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	nodes, err := a.store.ListNodes(ctx, 10000, 0)
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	agents, routes := a.tunnels.Routes(user.WorkspaceID, user.ID, user.WorkspaceRole == "owner", ids)
	status := make([]gatewayStatus, len(list))
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, g := range list {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			out := &status[i]
			*out = gatewayStatus{ID: g.ID, gatewayPolicy: a.scheduler.get(g), PeerMS: map[string]int{}, Diagnostic: "unreachable", Region: g.Region, Origin: g.Origin, Ingress: !g.NoIngress, Agent: !g.NoAgent, Peers: map[string]bool{}}
			st := a.probeGateway(ctx, g)
			if !st.Online {
				out.Diagnostic = st.Diagnostic
				return
			}
			out.Online = true
			out.Load = out.load(st.Active)
			out.Diagnostic = ""
			for _, other := range list {
				if !other.SameNetwork(g) || other.ID == g.ID {
					continue
				}
				out.PeerMS[other.ID] = st.PeerMS[other.ID]
				out.Peers[other.ID] = st.Peers[other.ID]
				if user.Role == "admin" && st.Addresses[other.ID] != "" {
					if out.Addresses == nil {
						out.Addresses = map[string]string{}
					}
					out.Addresses[other.ID] = st.Addresses[other.ID]
				}
			}
		})
	}
	wg.Wait()
	return map[string]any{"persistent": a.scheduler.file != "", "manage": user.Role == "admin", "gateways": status, "changes": a.tunnels.RouteChanges(ids), "agents": agents, "routes": routes}
}

type statusProbe struct {
	ready   chan struct{}
	expires time.Time
	result  gatewayStatus
}

// Overlapping CLI discovery calls share one probe per configured identity.
// Per-Workspace filtering is performed only after reading the internal result.
func (a *API) probeGateway(ctx context.Context, g tunnel.Gateway) gatewayStatus {
	for {
		if ctx.Err() != nil {
			return gatewayStatus{Diagnostic: "unreachable"}
		}
		entry := &statusProbe{ready: make(chan struct{})}
		value, loaded := a.gatewayHealth.LoadOrStore(g.ID, entry)
		p := value.(*statusProbe)
		if !loaded {
			go func() {
				defer close(p.ready)
				probe, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				p.result = readStatus(probe, g)
				p.expires = time.Now().Add(time.Second)
			}()
		}
		select {
		case <-p.ready:
			if time.Now().Before(p.expires) {
				return p.result
			}
			a.gatewayHealth.CompareAndDelete(g.ID, p)
		case <-ctx.Done():
			return gatewayStatus{Diagnostic: "unreachable"}
		}
	}
}
func readStatus(ctx context.Context, g tunnel.Gateway) gatewayStatus {
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	bad := gatewayStatus{Diagnostic: "unreachable"}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(g.Origin, "/")+"/api/v1/gateway/stats", nil)
	if err != nil {
		return bad
	}
	req.Header.Set("Authorization", "Bearer "+g.Key)
	resp, err := client.Do(req)
	if err != nil {
		return bad
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return gatewayStatus{Diagnostic: "stats_rejected"}
	}
	var st gatewayStatus
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&st) != nil || st.ID != g.ID {
		return gatewayStatus{Diagnostic: "identity_mismatch"}
	}
	st.Online = true
	return st
}
