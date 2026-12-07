package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
)

// socketTarget is provisioned by the Noderivo operator, never by a browser or
// CLI request. A Service ID is the existing internal binding of one Resource
// TCP capability; Node and port are checked again against live discovery.
type socketTarget struct {
	ResourceID string `json:"resource_id"`
	ServiceID  string `json:"service_id"`
	NodeID     string `json:"node_id"`
	Port       int    `json:"port"`
	Path       string `json:"path"`
	StartPath  string `json:"start_path,omitempty"`
}

var safeStartPath = regexp.MustCompile(`^/[A-Za-z0-9_/-]*$`)

func (a *API) SetSocketTargetsJSON(raw string) error {
	if strings.TrimSpace(raw) == "" {
		a.socketTargets = nil
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var entries []socketTarget
	if err := decoder.Decode(&entries); err != nil {
		return fmt.Errorf("invalid resource socket targets: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("invalid trailing resource socket targets")
	}
	if len(entries) > 64 {
		return errors.New("too many resource socket targets")
	}
	targets := make(map[string]socketTarget, len(entries))
	for _, entry := range entries {
		if !resourceIDPattern.MatchString(entry.ResourceID) || !resourceIDPattern.MatchString(entry.ServiceID) || !resourceIDPattern.MatchString(entry.NodeID) || entry.Port < 1 || entry.Port > 65535 ||
			!filepath.IsAbs(entry.Path) || filepath.Clean(entry.Path) != entry.Path || len(entry.Path) > 100 || strings.ContainsRune(entry.Path, 0) {
			return errors.New("invalid resource socket target")
		}
		if entry.StartPath == "" {
			entry.StartPath = "/"
		}
		if len(entry.StartPath) > 128 || !safeStartPath.MatchString(entry.StartPath) || strings.Contains(entry.StartPath, "//") {
			return errors.New("invalid resource start path")
		}
		for _, segment := range strings.Split(entry.StartPath, "/") {
			if segment == "." || segment == ".." {
				return errors.New("invalid resource start path")
			}
		}
		if _, exists := targets[entry.ServiceID]; exists {
			return errors.New("duplicate resource socket target")
		}
		targets[entry.ServiceID] = entry
	}
	a.socketTargets = targets
	return nil
}

func (a *API) relayEndpoint(service domain.Service, resourceID string) (protocol.ServiceEndpoint, error) {
	endpoint, err := relayEndpoint(service)
	if err != nil {
		return endpoint, err
	}
	if endpoint.Type != "docker" {
		return endpoint, nil
	}
	if target, ok := a.socketTargets[service.ID]; ok && target.NodeID == service.NodeID && target.Port == endpoint.Port && (resourceID == "" || target.ResourceID == resourceID) {
		endpoint.FallbackSocket = target.Path
	}
	return endpoint, nil
}

func (a *API) resourceStartPath(service domain.Service, resourceID string) string {
	if target, ok := a.socketTargets[service.ID]; ok && target.ResourceID == resourceID && target.NodeID == service.NodeID && target.Port == service.EndpointPort {
		return target.StartPath
	}
	return "/"
}
