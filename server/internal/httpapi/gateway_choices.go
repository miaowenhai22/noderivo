package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/store"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

func (a *API) choices(ctx context.Context, workspace, node string, agent bool) ([]gateway.Candidate, error) {
	if len(a.gateways) == 0 {
		return []gateway.Candidate{}, nil
	}
	st, ok := a.store.(store.WorkspaceSettingsStore)
	if !ok {
		return nil, errors.New("missing settings")
	}
	origin, err := st.EffectiveGatewayOrigin(ctx, workspace, node)
	if err != nil {
		return nil, err
	}
	anchor, err := a.gatewayForOrigin(workspace, origin)
	if err != nil {
		return nil, err
	}
	// An explicit empty array signals legacy Controller assignment. A mesh
	// without an eligible node must never be downgraded to that mode.
	if anchor == nil || anchor.Mesh == "" {
		return []gateway.Candidate{}, nil
	}
	list := []gateway.Candidate{}
	for _, g := range a.availableGateways(workspace) {
		if !anchor.SameNetwork(g) {
			continue
		}
		address := g.Origin
		if agent {
			if g.NoAgent || origin != "" && g != *anchor {
				continue
			}
			address = g.AgentAddress()
		} else if g.NoIngress {
			continue
		}
		p := a.scheduler.get(g)
		if p.Maintenance {
			continue
		}
		list = append(list, gateway.Candidate{ID: g.ID, Origin: address, Priority: p.Priority, Region: g.Region, Weight: p.Weight, ManualOnly: !p.Automatic && !(agent && origin != "")})
	}
	if len(list) == 0 {
		return nil, errors.New("no eligible gateway")
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}
func (a *API) agentChoices(r *http.Request) ([]gateway.Candidate, error) {
	if len(a.gateways) == 0 {
		return []gateway.Candidate{}, nil
	}
	node := r.Context().Value(nodeIDKey{}).(string)
	st, ok := a.store.(interface {
		GatewayWorkspace(context.Context, string) (string, error)
	})
	if !ok {
		return nil, errors.New("unknown node")
	}
	workspace, err := st.GatewayWorkspace(r.Context(), node)
	if err != nil {
		return nil, err
	}
	return a.choices(r.Context(), workspace, node, true)
}
func (a *API) gatewayChoices(w http.ResponseWriter, r *http.Request) {
	var list []gateway.Candidate
	var err error
	if r.Context().Value(nodeIDKey{}) != nil {
		list, err = a.agentChoices(r)
		if err == nil && len(list) > 0 {
			byID := map[string]tunnel.Gateway{}
			for _, g := range a.gateways {
				byID[g.ID] = g
			}
			list = a.healthyCandidates(r.Context(), list, byID, nil)
			if len(list) == 0 {
				writeError(w, 503, "gateway_unavailable", "no healthy gateway")
				return
			}
		}
	} else {
		id := r.URL.Query().Get("service_id")
		if !resourceIDPattern.MatchString(id) {
			writeError(w, 400, "invalid_service", "expected service ID")
			return
		}
		svc, e := a.store.GetService(r.Context(), id)
		if handleStoreError(w, e) {
			return
		}
		if _, ok := a.servicePolicy(w, r, svc.ID); !ok {
			return
		}
		workspace := currentUser(r).WorkspaceID
		list, err = a.choices(r.Context(), workspace, svc.NodeID, false)
		if err == nil && len(list) > 0 {
			list = a.reachableIngress(r.Context(), workspace, svc.NodeID, list)
			if len(list) == 0 {
				writeError(w, 503, "gateway_unavailable", "no healthy route to Agent")
				return
			}
		}
	}
	if err != nil {
		writeError(w, 403, "gateway_unavailable", "gateway policy unavailable")
		return
	}
	writeJSON(w, 200, list)
}

// The ingress must be able to reach the Agent side, not just its own
// public health check. No business request has been created at this point.
func (a *API) reachableIngress(ctx context.Context, workspace, node string, list []gateway.Candidate) []gateway.Candidate {
	anchor, err := a.nodeGateway(ctx, workspace, node)
	if err != nil || !a.tunnels.AgentOnline(node) {
		return nil
	}
	dest, _, err := a.agentGateway(ctx, workspace, node, anchor)
	if err != nil || dest == nil || dest.NoAgent {
		return nil
	}
	p := a.scheduler.get(*dest)
	if p.Maintenance {
		return nil
	}
	st := a.probeGateway(ctx, *dest)
	if !st.Online || st.Active >= p.Capacity {
		return nil
	}
	routes := map[string]tunnel.Gateway{}
	for _, g := range a.availableGateways(workspace) {
		routes[g.ID] = g
	}
	return a.healthyCandidates(ctx, list, routes, dest)
}
func (a *API) healthyCandidates(ctx context.Context, list []gateway.Candidate, routes map[string]tunnel.Gateway, dest *tunnel.Gateway) []gateway.Candidate {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	ok := make([]bool, len(list))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, c := range list {
		g := routes[c.ID]
		if dest != nil && !dest.CanPair(g) {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			st := a.probeGateway(ctx, g)
			p := a.scheduler.get(g)
			if !st.Online || p.Maintenance || st.Active >= p.Capacity {
				return
			}
			list[i].Load = p.load(st.Active)
			if dest != nil {
				list[i].TargetID = dest.ID
			}
			if dest != nil && g.ID != dest.ID {
				if !st.Peers[dest.ID] {
					return
				}
				list[i].Cross = true
				list[i].PeerMS = st.PeerMS[dest.ID]
			}
			ok[i] = true
		})
	}
	wg.Wait()
	result := []gateway.Candidate{}
	for i, c := range list {
		if ok[i] {
			result = append(result, c)
		}
	}
	return result
}
