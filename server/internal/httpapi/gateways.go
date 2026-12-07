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
	console, err := url.Parse(a.consoleOrigin)
	if err != nil || console.Hostname() == "" || a.accessZone != routes["default"].Zone {
		return errors.New("Console origin and default gateway access zone must be configured consistently")
	}
	validZone := regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9]+$`)
	seen := map[tunnel.Gateway]bool{}
	for id, g := range routes {
		if id != "default" && !sharedGatewayID.MatchString(id) {
			parsed, err := uuid.Parse(id)
			if err != nil || parsed.String() != id {
				return errors.New("invalid Workspace assignment")
			}
		}
		if seen[g] {
			continue
		}
		if !validZone.MatchString(g.Zone) || len(g.Key) < 32 {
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
			if prior.Key == g.Key || strings.EqualFold(strings.TrimSuffix(prior.Origin, "/"), strings.TrimSuffix(g.Origin, "/")) || prior.Zone == g.Zone || strings.HasSuffix(prior.Zone, "."+g.Zone) || strings.HasSuffix(g.Zone, "."+prior.Zone) {
				return errors.New("distinct gateways require independent origins, keys and non-overlapping access zones")
			}
		}
		seen[g] = true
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
