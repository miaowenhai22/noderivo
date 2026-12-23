package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/miaonex/noderivo/internal/gateway"
)

type gatewayChoiceKey struct{}
type Client struct {
	gatewayMode string
	selector    gateway.Selector
	server      string
	token       string
	workspaceID string
	http        *http.Client
}

type LoginResponse struct {
	Token     string    `json:"token"`
	Username  string    `json:"username"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Identity struct {
	Username  string    `json:"username"`
	TokenName string    `json:"token_name"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Device struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type NetworkAddress struct {
	Address string `json:"address"`
	Prefix  int    `json:"prefix"`
	Family  string `json:"family"`
}

type NetworkInterface struct {
	Name         string           `json:"name"`
	State        string           `json:"state"`
	DefaultRoute bool             `json:"default_route"`
	Addresses    []NetworkAddress `json:"addresses"`
}

type Server struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Hostname     *string `json:"hostname"`
	OS           *string `json:"os"`
	OSVersion    *string `json:"os_version"`
	Architecture *string `json:"architecture"`
	AgentVersion *string `json:"agent_version"`
	Status       string  `json:"status"`
	Identity     struct {
		NodeID       string  `json:"node_id"`
		MachineID    *string `json:"machine_id"`
		Hostname     *string `json:"hostname"`
		OS           *string `json:"os"`
		OSVersion    *string `json:"os_version"`
		Architecture *string `json:"architecture"`
		AgentVersion *string `json:"agent_version"`
	} `json:"identity"`
	LocalNetwork struct {
		PrimaryAddress *NetworkAddress    `json:"primary_address"`
		Interfaces     []NetworkInterface `json:"interfaces"`
		ObservedAt     *time.Time         `json:"observed_at"`
		ChangedAt      *time.Time         `json:"changed_at"`
	} `json:"local_network"`
	ObservedSource *struct {
		Address    string    `json:"address"`
		ObservedAt time.Time `json:"observed_at"`
		ChangedAt  time.Time `json:"changed_at"`
	} `json:"observed_source"`
}

type Business struct {
	ID             string  `json:"id"`
	Slug           string  `json:"slug"`
	Name           string  `json:"name"`
	Description    *string `json:"description"`
	ComponentCount int     `json:"component_count"`
	ResourceCount  int     `json:"resource_count"`
	Health         string  `json:"health"`
}

type Capability struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

type Placement struct {
	ID          string  `json:"id"`
	NodeID      string  `json:"node_id"`
	NodeName    string  `json:"node_name"`
	RuntimeType string  `json:"runtime_type"`
	RuntimeRef  *string `json:"runtime_ref"`
	Status      string  `json:"status"`
}

type Component struct {
	ID               string       `json:"id"`
	Slug             string       `json:"slug"`
	Name             string       `json:"name"`
	DisplayName      string       `json:"display_name"`
	Kind             string       `json:"kind"`
	Status           string       `json:"status"`
	DisplayStatus    string       `json:"display_status"`
	LocationSummary  string       `json:"location_summary"`
	AvailableActions []string     `json:"available_actions"`
	Capabilities     []Capability `json:"capabilities"`
	Placements       []Placement  `json:"placements"`
	Businesses       []Business   `json:"businesses"`
}

type BusinessComponents struct {
	Business Business    `json:"business"`
	Items    []Component `json:"items"`
}

type ConnectPlan struct {
	Business     Business   `json:"business"`
	AccessPolicy string     `json:"access_policy"`
	Component    Component  `json:"component"`
	Capability   Capability `json:"capability"`
	Placement    Placement  `json:"placement"`
	ServiceID    string     `json:"service_id"`
	// Service and Node are non-serialized test compatibility fields. They are
	// not part of the Business-first wire contract.
	Service struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Slug string `json:"slug"`
		Type string `json:"type"`
	} `json:"-"`
	Node struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"-"`
	Transport struct {
		Type        string `json:"type"`
		HostAlias   string `json:"host_alias"`
		AgentPath   string `json:"agent_path"`
		ContainerID string `json:"container_id"`
	} `json:"transport"`
	Target struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	} `json:"target"`
	Client struct {
		Scheme string `json:"scheme"`
	} `json:"client"`
}

type TunnelSession struct {
	chosen        string
	StreamFIN     bool   `json:"stream_fin"`
	GatewayOrigin string `json:"gateway_origin,omitempty"`
	SessionID     string `json:"session_id"`
	RelayURL      string `json:"relay_url"`
	Ticket        string `json:"ticket"`
	ExpiresIn     int    `json:"expires_in"`
	Status        string `json:"status"`
	CloseReason   string `json:"close_reason"`
}

type tunnelAuditInput struct {
	ServiceID     string `json:"service_id"`
	Transport     string `json:"transport_type"`
	LocalHost     string `json:"local_host"`
	LocalPort     int    `json:"local_port"`
	TargetHost    string `json:"target_host"`
	TargetPort    int    `json:"target_port"`
	ClientVersion string `json:"client_version"`
}

func NewClient(cfg Config) *Client {
	return &Client{server: cfg.Server, token: cfg.Token, workspaceID: cfg.WorkspaceID, http: &http.Client{Timeout: 15 * time.Second}}
}

type CLIWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type WorkspaceList struct {
	Items    []CLIWorkspace `json:"items"`
	ActiveID string         `json:"active_workspace_id"`
}

func (c *Client) Workspaces(ctx context.Context) (WorkspaceList, error) {
	var out WorkspaceList
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/workspaces", nil, &out, true)
	return out, err
}

func (c *Client) Login(ctx context.Context, username, password, name string) (LoginResponse, error) {
	var out LoginResponse
	err := c.request(ctx, http.MethodPost, "/api/v1/cli/login", map[string]string{"username": username, "password": password, "name": name}, &out, false)
	return out, err
}

func (c *Client) Whoami(ctx context.Context) (Identity, error) {
	var out Identity
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/whoami", nil, &out, true)
	return out, err
}

func (c *Client) Logout(ctx context.Context) error {
	return c.request(ctx, http.MethodDelete, "/api/v1/cli/token", nil, nil, true)
}

func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var out struct {
		Items []Device `json:"items"`
	}
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/devices", nil, &out, true)
	return out.Items, err
}

func (c *Client) Servers(ctx context.Context) ([]Server, error) {
	var out struct {
		Items []Server `json:"items"`
	}
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/servers", nil, &out, true)
	return out.Items, err
}

func (c *Client) Businesses(ctx context.Context) ([]Business, error) {
	var out struct {
		Items []Business `json:"items"`
	}
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/businesses", nil, &out, true)
	return out.Items, err
}

func (c *Client) Components(ctx context.Context, business string) (BusinessComponents, error) {
	var out BusinessComponents
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/businesses/"+url.PathEscape(business)+"/components", nil, &out, true)
	return out, err
}

func (c *Client) Resources(ctx context.Context, business string) ([]Component, error) {
	var out struct {
		Items []Component `json:"items"`
	}
	path := "/api/v1/cli/resources"
	if strings.TrimSpace(business) != "" {
		path += "?business=" + url.QueryEscape(business)
	}
	err := c.request(ctx, http.MethodGet, path, nil, &out, true)
	return out.Items, err
}

func (c *Client) ResolveCapability(ctx context.Context, selector string) (ConnectPlan, error) {
	return c.ResolveCapabilityTarget(ctx, selector, "", "")
}

func (c *Client) ResolveCapabilityTarget(ctx context.Context, selector, nodeID, placementID string) (ConnectPlan, error) {
	var out ConnectPlan
	query := url.Values{"selector": {selector}}
	if nodeID != "" {
		query.Set("node_id", nodeID)
	}
	if placementID != "" {
		query.Set("placement_id", placementID)
	}
	err := c.request(ctx, http.MethodGet, "/api/v1/cli/connect?"+query.Encode(), nil, &out, true)
	return out, err
}

func (c *Client) CreateTunnelSession(ctx context.Context, serviceID string, localPort int, version string) (TunnelSession, error) {
	return c.CreateTunnelSessionWithGrant(ctx, serviceID, localPort, version, nil)
}

func (c *Client) CreateTunnelSessionWithGrant(ctx context.Context, serviceID string, localPort int, version string, grant *CLIGrantProof) (TunnelSession, error) {
	var out TunnelSession
	input := map[string]any{"service_id": serviceID, "local_port": localPort, "client_version": version}
	if grant != nil {
		input["grant_id"] = grant.GrantID
		input["grant_secret"] = grant.Secret
		input["device_nonce"] = grant.Nonce
		input["device_signature"] = grant.Signature
	}
	mode := c.gatewayMode
	if mode == "" {
		mode = os.Getenv("NODERIVO_CLI_GATEWAY")
	}
	if mode == "" {
		mode = "auto"
	}
	var list []gateway.Candidate
	if err := c.discover(ctx, serviceID, &list); err != nil {
		if mode == "auto" && errors.Is(err, errLegacyGateway) {
			list = []gateway.Candidate{}
		} else {
			return out, err
		}
	}
	choice, err := c.selector.Pick(ctx, mode, list)
	if err != nil {
		return out, err
	}
	ctx = context.WithValue(ctx, gatewayChoiceKey{}, choice)
	err = c.request(ctx, http.MethodPost, "/api/tunnel-sessions", input, &out, true)
	out.chosen = choice
	return out, err
}

var errLegacyGateway = errors.New("gateway selection unsupported")

func (c *Client) discover(ctx context.Context, serviceID string, list *[]gateway.Candidate) error {
	return c.request(ctx, http.MethodGet, "/api/v1/cli/gateways?service_id="+url.QueryEscape(serviceID), nil, list, true)
}
func (c *Client) TunnelSessionStatus(ctx context.Context, sessionID string) (TunnelSession, error) {
	var out TunnelSession
	err := c.request(ctx, http.MethodGet, "/api/tunnel-sessions/"+url.PathEscape(sessionID), nil, &out, true)
	return out, err
}

func (c *Client) RelayURL(path string) (string, error) {
	base, err := url.Parse(c.server)
	if err != nil {
		return "", err
	}
	reference, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	resolved := base.ResolveReference(reference)
	if !strings.EqualFold(resolved.Host, base.Host) {
		return "", errors.New("relay URL does not match the configured server")
	}
	switch resolved.Scheme {
	case "https":
		resolved.Scheme = "wss"
	case "http":
		resolved.Scheme = "ws"
	default:
		return "", errors.New("unsupported relay URL scheme")
	}
	return resolved.String(), nil
}

func (c *Client) CreateTunnelAudit(ctx context.Context, plan ConnectPlan, localPort int, version string) (string, error) {
	serviceID := plan.ServiceID
	if serviceID == "" {
		serviceID = plan.Service.ID
	}
	input := tunnelAuditInput{ServiceID: serviceID, Transport: plan.Transport.Type, LocalHost: "127.0.0.1", LocalPort: localPort, TargetHost: plan.Target.Host, TargetPort: plan.Target.Port, ClientVersion: version}
	var out struct {
		ID string `json:"id"`
	}
	err := c.request(ctx, http.MethodPost, "/api/v1/cli/tunnels", input, &out, true)
	return out.ID, err
}

func (c *Client) UpdateTunnelAudit(ctx context.Context, id, status, result string) error {
	body := map[string]any{"status": status}
	if result != "" {
		body["result"] = result
	}
	return c.request(ctx, http.MethodPatch, "/api/v1/cli/tunnels/"+url.PathEscape(id), body, nil, true)
}

func (c *Client) request(ctx context.Context, method, path string, body, out any, authenticated bool) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authenticated {
		if path == "/api/tunnel-sessions" {
			if id, ok := ctx.Value(gatewayChoiceKey{}).(string); ok {
				req.Header.Set("X-Noderivo-Gateway", id)
			}
			req.Header.Set("X-Noderivo-Stream", "fin/1")
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		if c.workspaceID != "" && path != "/api/v1/cli/workspaces" {
			req.Header.Set("X-Noderivo-Workspace", c.workspaceID)
		}
	}
	response, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Noderivo API: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if strings.HasPrefix(path, "/api/v1/cli/gateways?") && (response.StatusCode == 404 || response.StatusCode == 405) {
			return errLegacyGateway
		}
		var apiError struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&apiError)
		message := strings.TrimSpace(apiError.Error.Message)
		if message == "" {
			message = response.Status
		}
		if response.StatusCode == http.StatusUnauthorized && authenticated {
			message += "; run " + loginHint(c.server) + " again"
		}
		return errors.New(message)
	}
	if out == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode Noderivo response: %w", err)
	}
	return nil
}
