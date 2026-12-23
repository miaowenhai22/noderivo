package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

const hostedResourceZone = "r.noderivo.com"

var sharedGatewayID = regexp.MustCompile(`^shared/[a-z0-9][a-z0-9-]{0,62}$`)

// LoadGateways installs the operator-owned Workspace assignment before serving.
func (a *API) LoadGateways(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return errors.New("NODERIVO_GATEWAYS_FILE must name a readable configuration file")
	}
	var routes map[string]tunnel.Gateway
	if json.Unmarshal(data, &routes) != nil || routes["default"].Origin == "" {
		return errors.New("gateway configuration requires a default")
	}
	// Only the hosted default can omit its zone. Never rewrite an explicit
	// route or inherit the official wildcard on a tenant gateway.
	d := routes["default"]
	if d.Official && d.Zone == "" && a.consoleOrigin == "https://console.noderivo.com" {
		d.Zone = hostedResourceZone
		routes["default"] = d
	}
	console, err := url.Parse(a.consoleOrigin)
	if err != nil || console.Hostname() == "" || a.accessZone != routes["default"].Zone {
		return errors.New("Console origin and default gateway access zone must be configured consistently")
	}
	validZone := regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9]+$`)
	seen := map[tunnel.Gateway]bool{}
	meshSizes := map[string]int{}
	for id, g := range routes {
		if id != "default" && !sharedGatewayID.MatchString(id) {
			parsed, err := uuid.Parse(id)
			if err != nil || parsed.String() != id {
				return errors.New("invalid Workspace assignment")
			}
		}
		if g.ID != "" && !gateway.ValidID.MatchString(g.ID) || g.Mesh != "" && (!gateway.ValidID.MatchString(g.Mesh) || g.ID == "") || g.Priority < 0 || g.Priority > 1000 || g.NoAgent && g.NoIngress {
			return errors.New("invalid gateway identity, mesh or role")
		}
		if g.AgentOrigin != "" {
			if _, err := gateway.Endpoint(g.AgentOrigin, gateway.ControlPath); err != nil {
				return err
			}
		}
		if seen[g] {
			continue
		}
		if g.Mesh != "" {
			meshSizes[g.Mesh]++
			if meshSizes[g.Mesh] > 64 {
				return errors.New("gateway mesh exceeds 64 nodes")
			}
		}
		if len(g.Zone) > 253 || !validZone.MatchString(g.Zone) || len(g.Key) < 32 {
			return errors.New("invalid gateway access zone or key")
		}
		if _, err := gateway.Endpoint(g.Origin, gateway.ControlPath); err != nil {
			return err
		}
		host := strings.ToLower(console.Hostname())
		if host == g.Zone || strings.HasSuffix(host, "."+g.Zone) {
			return errors.New("Console hostname overlaps gateway zone")
		}
		for prior := range seen {
			if prior.ID != "" && prior.ID == g.ID || prior.Key == g.Key {
				return errors.New("distinct gateways require independent identities and keys")
			}
			sameMesh := g.Mesh != "" && prior.Mesh == g.Mesh
			if sameMesh && !prior.SameNetwork(g) || !sameMesh && prior.Zone == g.Zone ||
				strings.HasSuffix(prior.Zone, "."+g.Zone) || strings.HasSuffix(g.Zone, "."+prior.Zone) {
				return errors.New("only gateways in the same trust group can share an access zone")
			}
		}
		seen[g] = true
	}
	endpoints := map[string]tunnel.Gateway{}
	for route := range seen {
		for _, address := range []string{route.Origin, route.AgentAddress()} {
			u, _ := url.Parse(address)
			host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			port := u.Port()
			if port == "" {
				port = "443"
				if u.Scheme == "http" {
					port = "80"
				}
			}
			identity := host + ":" + port
			if prev, exists := endpoints[identity]; exists && prev != route {
				return errors.New("gateway origin shared by distinct identities")
			}
			endpoints[identity] = route
			for owner := range seen {
				if host == owner.Zone || strings.HasSuffix(host, "."+owner.Zone) {
					return errors.New("gateway origin overlaps resource zone")
				}
			}
		}
	}
	a.gateways = routes
	return nil
}

func (a *API) workspaceGateway(workspace string) *tunnel.Gateway {
	if a.gateways == nil {
		return nil
	}
	g, ok := a.gateways[workspace]
	if !ok {
		g = a.gateways["default"]
	}
	return &g
}

func (a *API) ConfigureOfficialQuota(env func(string) string) error {
	limits := []int{120, 5}
	for i, key := range []string{"NODERIVO_OFFICIAL_STARTS_PER_HOUR", "NODERIVO_OFFICIAL_CONCURRENT"} {
		if raw := env(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 {
				return fmt.Errorf("%s must be positive", key)
			}
			limits[i] = n
		}
	}
	if st, ok := a.store.(interface {
		AdmitOfficialHour(context.Context, string, int) (bool, error)
	}); ok {
		a.tunnels.ConfigureOfficialQuota(limits[1], func(workspace string) (bool, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			return st.AdmitOfficialHour(ctx, workspace, limits[0])
		})
	}
	return nil
}
