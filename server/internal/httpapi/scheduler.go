package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miaonex/noderivo/server/internal/tunnel"
)

type gatewayPolicy struct {
	Priority    int  `json:"priority"`
	Weight      int  `json:"weight"`
	Capacity    int  `json:"capacity"`
	Automatic   bool `json:"automatic"`
	Maintenance bool `json:"maintenance"`
}
type scheduler struct {
	writer    sync.Mutex
	mu        sync.RWMutex
	policies  map[string]gatewayPolicy
	file, key string
}

func (p gatewayPolicy) valid() bool {
	return p.Priority >= 0 && p.Priority <= 1000 && p.Weight >= 1 && p.Weight <= 1000 && p.Capacity >= 1 && p.Capacity <= 1000000
}
func (p gatewayPolicy) load(active int) int { return min(100, max(0, active)*100/p.Capacity) }
func (s *scheduler) get(g tunnel.Gateway) gatewayPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p, ok := s.policies[g.ID]; ok {
		return p
	}
	return gatewayPolicy{Priority: g.Priority, Weight: 100, Capacity: 1024, Automatic: true}
}
func (a *API) ConfigureScheduling(getenv func(string) string) error {
	s := &a.scheduler
	s.key = getenv("NODERIVO_INGRESS_KEY")
	s.file = getenv("NODERIVO_SCHEDULER_FILE")
	if s.key != "" && (len(s.key) < 32 || strings.ContainsAny(s.key, " \t\n\r") || a.gatewayKeyOK(s.key)) {
		return errors.New("ingress requires independent key of at least 32 bytes")
	}
	s.policies = map[string]gatewayPolicy{}
	if s.file != "" {
		data, err := os.ReadFile(s.file)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil {
			if json.Unmarshal(data, &s.policies) != nil || s.policies == nil {
				return errors.New("invalid gateway policies")
			}
			for id, p := range s.policies {
				found := false
				for _, g := range a.gateways {
					if g.Mesh != "" && g.ID == id {
						found = true
					}
				}
				if !found || !p.valid() {
					return errors.New("unknown gateway or invalid scheduling policy")
				}
			}
		}
	}
	a.tunnels.GatewayLimit = func(g tunnel.Gateway) int {
		p := s.get(g)
		if p.Maintenance {
			return 0
		}
		return p.Capacity
	}
	return nil
}
func savePolicies(path string, policies map[string]gatewayPolicy) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".scheduler-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(policies)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
func (a *API) setGatewayPriority(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Priority    *int  `json:"priority"`
		Weight      *int  `json:"weight"`
		Capacity    *int  `json:"capacity"`
		Automatic   *bool `json:"automatic"`
		Maintenance *bool `json:"maintenance"`
	}
	if decodeJSONLimit(w, r, &in, 4096) != nil {
		return
	}
	if in.Priority == nil && in.Weight == nil && in.Capacity == nil && in.Automatic == nil && in.Maintenance == nil {
		writeError(w, 400, "invalid_policy", "missing policy")
		return
	}
	user := currentUser(r)
	for _, g := range a.availableGateways(user.WorkspaceID) {
		if g.Mesh == "" || g.ID != r.PathValue("gateway") {
			continue
		}
		s := &a.scheduler
		s.writer.Lock()
		defer s.writer.Unlock()
		p := s.get(g)
		if in.Priority != nil {
			p.Priority = *in.Priority
		}
		if in.Weight != nil {
			p.Weight = *in.Weight
		}
		if in.Capacity != nil {
			p.Capacity = *in.Capacity
		}
		if in.Automatic != nil {
			p.Automatic = *in.Automatic
		}
		if in.Maintenance != nil {
			p.Maintenance = *in.Maintenance
		}
		if !p.valid() {
			writeError(w, 400, "invalid_policy", "invalid gateway policy")
			return
		}
		next := map[string]gatewayPolicy{}
		for k, v := range s.policies {
			next[k] = v
		}
		next[g.ID] = p
		if s.file != "" && savePolicies(s.file, next) != nil {
			writeError(w, 500, "policy_write_failed", "unable to persist policy")
			return
		}
		s.mu.Lock()
		s.policies = next
		s.mu.Unlock()
		a.logger.Info("gateway policy changed", "gateway", g.ID, "actor", user.ID, "policy", p)
		w.WriteHeader(204)
		return
	}
	writeError(w, 404, "not_found", "gateway unavailable")
}

// Affinity only influences placement. It never authenticates a resource request.
func (s *scheduler) sign(host, id, expires string) string {
	mac := hmac.New(sha256.New, []byte(s.key))
	mac.Write([]byte(host + "\n" + id + "\n" + expires))
	return expires + "." + hex.EncodeToString(mac.Sum(nil))
}
func (s *scheduler) sticky(token, host, id string, now int64) bool {
	exp, _, _ := strings.Cut(token, ".")
	t, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && t > now && hmac.Equal([]byte(token), []byte(s.sign(host, id, exp)))
}

// DNS can be queried before a handoff. Only consult a placement already
// known to this Controller, never resolve an arbitrary tenant resource.
func (a *API) placementHint(host, zone string) *tunnel.Gateway {
	if a.access == nil || a.tunnels == nil {
		return nil
	}
	rid, ok := resourceFromHost(host, zone)
	if !ok {
		return nil
	}
	var node, workspace, origin string
	var latest time.Time
	now := time.Now()
	a.access.mu.Lock()
	for _, s := range a.access.sessions {
		if s.resourceID != rid || s.routingNode == "" || !s.lastUsed.After(latest) || !s.expires.After(now) || now.Sub(s.lastUsed) > s.effectiveIdleTTL() {
			continue
		}
		latest = s.lastUsed
		node = s.routingNode
		workspace = s.workspaceID
		origin = s.gatewayOrigin
	}
	a.access.mu.Unlock()
	if node == "" {
		return nil
	}
	anchor, ok := a.availableGateways(workspace)[origin]
	if !ok || anchor.Zone != zone {
		return nil
	}
	dest, _ := a.gatewayByID(workspace, &anchor, a.tunnels.AgentChoice(node), true)
	return dest
}
func (a *API) ingress(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s := &a.scheduler
	if s.key == "" || !hmac.Equal([]byte(s.key), []byte(bearerToken(r.Header.Get("Authorization")))) {
		http.Error(w, "unauthorized", 401)
		return
	}
	q := r.URL.Query()
	host := strings.ToLower(q.Get("host"))
	prefix, zone, _ := strings.Cut(host, ".")
	if !resourceHostPattern.MatchString(prefix) || zone == "" || len(q.Get("region")) > 64 {
		http.Error(w, "invalid host or region", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2500*time.Millisecond)
	defer cancel()
	dest := a.placementHint(host, zone)
	type option struct {
		g      tunnel.Gateway
		score  int
		reason string
	}
	options := make(chan option, 64) // LoadGateways caps distinct IDs in a mesh.
	seen := map[string]bool{}
	now := time.Now().Unix()
	var wg sync.WaitGroup
	for name, g := range a.gateways {
		if name != "default" && !sharedGatewayID.MatchString(name) || g.Zone != zone || g.Mesh == "" || g.NoIngress || seen[g.ID] {
			continue
		}
		seen[g.ID] = true
		wg.Go(func() {
			st := a.probeGateway(ctx, g)
			p := s.get(g)
			if !st.Online || !p.Automatic || p.Maintenance || st.Active >= p.Capacity {
				return
			}
			score := p.Priority*10 + p.load(st.Active)*100/p.Weight
			reason := "healthy"
			if dest != nil {
				if !dest.CanPair(g) || s.get(*dest).Maintenance {
					return
				}
				if g.ID != dest.ID {
					if !st.Peers[dest.ID] {
						return
					}
					score += 5 + st.PeerMS[dest.ID]
				}
			}
			if g.Region != "" && q.Get("region") == g.Region {
				score -= 75
				reason = "region"
			}
			if s.sticky(q.Get("affinity"), host, g.ID, now) {
				score = -100000
				reason = "affinity"
			}
			options <- option{g, score, reason}
		})
	}
	wg.Wait()
	close(options)
	var best option
	for v := range options {
		if best.g.ID == "" || v.score < best.score || v.score == best.score && v.g.ID < best.g.ID {
			best = v
		}
	}
	if best.g.ID == "" {
		http.Error(w, "no eligible ingress", 503)
		return
	}
	writeJSON(w, 200, map[string]any{"id": best.g.ID, "origin": best.g.Origin, "ttl": 30, "reason": best.reason, "affinity": s.sign(host, best.g.ID, strconv.FormatInt(now+1800, 10))})
}
