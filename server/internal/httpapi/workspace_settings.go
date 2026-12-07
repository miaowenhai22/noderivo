package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/miaonex/noderivo/server/internal/store"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

func (a *API) availableGateways(workspace string) map[string]tunnel.Gateway {
	options := map[string]tunnel.Gateway{}
	for id, g := range a.gateways {
		if id == "default" || id == workspace || strings.HasPrefix(id, "shared/") {
			options[g.Origin] = g
		}
	}
	return options
}

func (a *API) nodeGateway(ctx context.Context, workspace, node string) (*tunnel.Gateway, error) {
	if len(a.gateways) == 0 {
		return nil, nil
	}
	settings, ok := a.store.(store.WorkspaceSettingsStore)
	if !ok {
		return nil, errors.New("gateway preferences unavailable")
	}
	origin, err := settings.EffectiveGatewayOrigin(ctx, workspace, node)
	if err != nil {
		return nil, err
	}
	if origin == "" {
		return a.workspaceGateway(workspace), nil
	}
	g, ok := a.availableGateways(workspace)[origin]
	if !ok {
		return nil, errors.New("selected gateway unavailable")
	}
	return &g, nil
}

func (a *API) workspaceSettings(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if r.PathValue("id") != user.WorkspaceID {
		writeError(w, 404, "not_found", "Workspace not active")
		return
	}
	settings, ok := a.store.(store.WorkspaceSettingsStore)
	if !ok {
		writeError(w, 503, "unavailable", "Workspace settings unavailable")
		return
	}
	if r.Method == "GET" {
		p, err := settings.GatewayPreferences(r.Context(), user.WorkspaceID)
		if handleStoreError(w, err) {
			return
		}
		options := []string{}
		official := map[string]bool{}
		for origin, route := range a.availableGateways(user.WorkspaceID) {
			official[origin] = route.Official
			options = append(options, origin)
		}
		sort.Strings(options)
		inherited := ""
		if g := a.workspaceGateway(user.WorkspaceID); g != nil {
			inherited = g.Origin
		}
		writeJSON(w, 200, map[string]any{"preferences": p, "gateways": options, "official": official, "inherited": inherited})
		return
	}
	if user.WorkspaceRole != "owner" {
		writeError(w, 403, "forbidden", "Workspace owner required")
		return
	}
	if r.Method == "PATCH" {
		var input struct {
			Name string `json:"name"`
		}
		if decodeJSON(w, r, &input) != nil {
			return
		}
		name := strings.TrimSpace(input.Name)
		if name == "" || utf8.RuneCountInString(name) > 100 {
			writeError(w, 400, "invalid_name", "expected 1 to 100 characters")
			return
		}
		if handleStoreError(w, settings.RenameWorkspace(r.Context(), user.WorkspaceID, user.ID, name)) {
			return
		}
	} else {
		var input struct {
			Origin *string `json:"origin"`
		}
		if decodeJSON(w, r, &input) != nil {
			return
		}
		node := r.PathValue("node")
		if node != "" && !resourceIDPattern.MatchString(node) {
			writeError(w, 400, "invalid_node", "invalid node ID")
			return
		}
		if input.Origin == nil {
			writeError(w, 400, "invalid_gateway", "origin required")
			return
		}
		if _, allowed := a.availableGateways(user.WorkspaceID)[*input.Origin]; *input.Origin != "" && !allowed {
			writeError(w, 400, "invalid_gateway", "gateway unavailable")
			return
		}
		if handleStoreError(w, settings.SetGatewayOrigin(r.Context(), user.WorkspaceID, user.ID, node, *input.Origin)) {
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
