package domain

import (
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

type Node struct {
	ID                      string              `json:"id"`
	Name                    string              `json:"name"`
	IPAddress               *string             `json:"ip_address"`
	Provider                *string             `json:"provider"`
	Region                  *string             `json:"region"`
	Environment             *string             `json:"environment"`
	Purpose                 *string             `json:"purpose"`
	Owner                   *string             `json:"owner"`
	Criticality             string              `json:"criticality"`
	ProtectionMode          string              `json:"protection_mode"`
	ManualRoles             []string            `json:"manual_roles"`
	RoleOverrides           map[string]string   `json:"role_overrides"`
	Roles                   []NodeRole          `json:"roles"`
	Hosting                 []HostedResource    `json:"hosting"`
	SuggestedPurpose        string              `json:"suggested_purpose"`
	EffectiveProtected      bool                `json:"effective_protected"`
	Impact                  NodeImpact          `json:"impact"`
	IngressRoutes           []IngressRoute      `json:"ingress_routes"`
	SSHHostAlias            *string             `json:"ssh_host_alias"`
	Hostname                *string             `json:"hostname"`
	OS                      *string             `json:"os"`
	OSVersion               *string             `json:"os_version"`
	Architecture            *string             `json:"architecture"`
	CPUCores                *int                `json:"cpu_cores"`
	MemoryTotal             *int64              `json:"memory_total"`
	LastSeenAt              *time.Time          `json:"last_seen_at"`
	SystemLastSuccessAt     *time.Time          `json:"system_last_success_at"`
	MetricsLastSuccessAt    *time.Time          `json:"metrics_last_success_at"`
	DockerLastSuccessAt     *time.Time          `json:"docker_last_success_at"`
	DockerLastAttemptAt     *time.Time          `json:"docker_last_attempt_at"`
	SystemErrorCode         *string             `json:"system_error_code"`
	MetricsErrorCode        *string             `json:"metrics_error_code"`
	DockerErrorCode         *string             `json:"docker_error_code"`
	AgentVersion            *string             `json:"agent_version"`
	DesiredAgentVersion     *string             `json:"desired_agent_version"`
	AgentUpgradeStatus      *string             `json:"agent_upgrade_status"`
	AgentUpgradeError       *string             `json:"agent_upgrade_error"`
	AgentUpgradeRequestedAt *time.Time          `json:"agent_upgrade_requested_at"`
	AgentUpgradeCompletedAt *time.Time          `json:"agent_upgrade_completed_at"`
	LatestAgentVersion      string              `json:"latest_agent_version"`
	AgentUpgradeAvailable   bool                `json:"agent_upgrade_available"`
	AgentControlOnline      bool                `json:"agent_control_online"`
	Identity                MachineIdentity     `json:"identity"`
	LocalNetwork            LocalNetwork        `json:"local_network"`
	ObservedSource          *NetworkObservation `json:"observed_source"`
	Status                  string              `json:"status"`
	CreatedAt               time.Time           `json:"created_at"`
	UpdatedAt               time.Time           `json:"updated_at"`
}

type MachineIdentity struct {
	NodeID       string  `json:"node_id"`
	MachineID    *string `json:"machine_id"`
	Hostname     *string `json:"hostname"`
	OS           *string `json:"os"`
	OSVersion    *string `json:"os_version"`
	Architecture *string `json:"architecture"`
	AgentVersion *string `json:"agent_version"`
}

type LocalNetwork struct {
	PrimaryAddress    *protocol.NetworkAddress    `json:"primary_address"`
	Interfaces        []protocol.NetworkInterface `json:"interfaces"`
	ObservedAt        *time.Time                  `json:"observed_at"`
	ChangedAt         *time.Time                  `json:"changed_at"`
	SnapshotChangedAt *time.Time                  `json:"snapshot_changed_at"`
}

type NetworkObservation struct {
	Address    string    `json:"address"`
	ObservedAt time.Time `json:"observed_at"`
	ChangedAt  time.Time `json:"changed_at"`
}

type BusinessSystem struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	NameSource  string               `json:"name_source"`
	Status      string               `json:"status"`
	Domains     []string             `json:"domains"`
	EntryPoints []BusinessEntryPoint `json:"entry_points"`
	Nodes       []BusinessNodeRef    `json:"nodes"`
	Upstreams   []string             `json:"upstreams"`
	Impact      string               `json:"impact"`
}

// Business is the stable user-facing owner of one or more Services. Runtime
// facts such as Node, Agent and Container remain on the Service instance.
type Business struct {
	ID          string    `json:"id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Description *string   `json:"description,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type BusinessInput struct {
	Slug        string  `json:"slug"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

// Component is the stable business resource. Capability describes what can be
// done with it; Placement describes where the same component currently runs.
type Component struct {
	ID                   string                `json:"id"`
	Slug                 string                `json:"slug"`
	Name                 string                `json:"name"`
	DisplayLabel         string                `json:"display_label,omitempty"`
	NeedsReview          bool                  `json:"needs_review"`
	DisplayName          string                `json:"display_name"`
	Kind                 string                `json:"kind"`
	Status               string                `json:"status"`
	DisplayStatus        string                `json:"display_status"`
	LocationSummary      string                `json:"location_summary"`
	AvailableActions     []string              `json:"available_actions"`
	Source               string                `json:"source"`
	Favorite             bool                  `json:"favorite"`
	Hidden               bool                  `json:"hidden"`
	AutoDiscovered       bool                  `json:"auto_discovered"`
	DiscoveryState       string                `json:"discovery_state"`
	LastDiscoveredAt     *time.Time            `json:"last_discovered_at,omitempty"`
	ContainerName        *string               `json:"container_name,omitempty"`
	ContainerImage       *string               `json:"container_image,omitempty"`
	ContainerNetworkMode *string               `json:"container_network_mode,omitempty"`
	ComposeProject       *string               `json:"compose_project,omitempty"`
	ComposeService       *string               `json:"compose_service,omitempty"`
	TCPPort              *int                  `json:"tcp_port,omitempty"`
	ServiceHint          *string               `json:"service_hint,omitempty"`
	WebProtocol          *string               `json:"web_protocol,omitempty"`
	EndpointSource       *string               `json:"endpoint_source,omitempty"`
	EndpointDeclared     bool                  `json:"endpoint_declared"`
	EndpointListening    bool                  `json:"endpoint_listening"`
	ListenAddress        *string               `json:"listen_address,omitempty"`
	Capabilities         []ComponentCapability `json:"capabilities"`
	Placements           []ComponentPlacement  `json:"placements"`
	Businesses           []Business            `json:"businesses"`
	ArchivedAt           *time.Time            `json:"archived_at,omitempty"`
	CreatedAt            time.Time             `json:"created_at"`
	UpdatedAt            time.Time             `json:"updated_at"`
	LegacyServiceID      string                `json:"-"`
}

type ComponentCapability struct {
	ID              string    `json:"id"`
	ComponentID     string    `json:"component_id"`
	Type            string    `json:"type"`
	Status          string    `json:"status"`
	LegacyServiceID string    `json:"-"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type ComponentPlacement struct {
	ID              string     `json:"id"`
	ComponentID     string     `json:"component_id"`
	NodeID          string     `json:"node_id"`
	NodeName        string     `json:"node_name"`
	NodeLastSeenAt  *time.Time `json:"-"`
	RuntimeType     string     `json:"runtime_type"`
	RuntimeRef      *string    `json:"runtime_ref,omitempty"`
	EndpointType    string     `json:"endpoint_type"`
	DialStrategy    string     `json:"dial_strategy,omitempty"`
	EndpointHost    string     `json:"-"`
	EndpointPort    int        `json:"-"`
	Status          string     `json:"status"`
	Source          string     `json:"source"`
	LegacyServiceID string     `json:"-"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type BusinessSummary struct {
	Business
	ComponentCount int    `json:"component_count"`
	ResourceCount  int    `json:"resource_count"`
	Health         string `json:"health"`
}

// ResourceInput contains the only user-editable Resource fields. Runtime,
// endpoint, Node, Capability and Placement remain server-owned evidence.
type ResourceInput struct {
	Name        string   `json:"name"`
	Slug        string   `json:"slug"`
	BusinessIDs []string `json:"business_ids"`
}

type CapabilityResolution struct {
	Business   Business
	Component  Component
	Capability ComponentCapability
	Placement  ComponentPlacement
}

type BusinessEntryPoint struct {
	EntryKey  string   `json:"entry_key"`
	Domain    string   `json:"domain"`
	Upstreams []string `json:"upstreams"`
	Redirects []string `json:"redirects,omitempty"`
}

type BusinessGroupingRule struct {
	EntryKey   string `json:"entry_key"`
	BusinessID string `json:"business_id"`
	Name       string `json:"name"`
}

type BusinessNodeRef struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type Problem struct {
	ID             string     `json:"id"`
	ProblemKey     string     `json:"problem_key"`
	Type           string     `json:"type"`
	Severity       string     `json:"severity"`
	NodeID         string     `json:"node_id"`
	NodeName       string     `json:"node_name"`
	WorkloadID     *string    `json:"workload_id"`
	WorkloadName   *string    `json:"workload_name"`
	ResourceKey    *string    `json:"resource_key"`
	Message        string     `json:"message"`
	DetectedAt     time.Time  `json:"detected_at"`
	LastObservedAt time.Time  `json:"last_observed_at"`
	ResolvedAt     *time.Time `json:"resolved_at"`
	Confirmed      bool       `json:"confirmed"`
	AcknowledgedAt *time.Time `json:"acknowledged_at"`
}

type Overview struct {
	Nodes             int `json:"nodes"`
	OnlineNodes       int `json:"online_nodes"`
	OfflineNodes      int `json:"offline_nodes"`
	UnknownNodes      int `json:"unknown_nodes"`
	Containers        int `json:"containers"`
	RunningContainers int `json:"running_containers"`
	StaleContainers   int `json:"stale_containers"`
	Problems          int `json:"problems"`
	InfoProblems      int `json:"info_problems"`
	PendingProblems   int `json:"pending_problems"`
	Attention         int `json:"attention"`
}

type ComposeProject struct {
	ID               string     `json:"id"`
	NodeID           string     `json:"node_id"`
	Name             string     `json:"name"`
	WorkingDirectory *string    `json:"working_directory"`
	ContainerCount   int        `json:"container_count"`
	RunningCount     int        `json:"running_count"`
	UnhealthyCount   int        `json:"unhealthy_count"`
	Status           string     `json:"status"`
	LastSeenAt       time.Time  `json:"last_seen_at"`
	RemovedAt        *time.Time `json:"removed_at"`
	Stale            bool       `json:"stale"`
}

type Container struct {
	ID                 string          `json:"id"`
	NodeID             string          `json:"node_id"`
	NodeName           string          `json:"node_name"`
	ContainerID        string          `json:"container_id"`
	Name               string          `json:"name"`
	Image              string          `json:"image"`
	State              string          `json:"state"`
	Status             string          `json:"status"`
	HealthStatus       *string         `json:"health_status"`
	ContainerCreatedAt *time.Time      `json:"created_at"`
	StartedAt          *time.Time      `json:"started_at"`
	FinishedAt         *time.Time      `json:"finished_at"`
	RestartCount       int             `json:"restart_count"`
	ExitCode           *int            `json:"exit_code"`
	Ports              []protocol.Port `json:"ports"`
	ComposeProjectID   *string         `json:"compose_project_id"`
	ComposeProject     *string         `json:"compose_project"`
	ComposeService     *string         `json:"compose_service"`
	ComposeOneoff      bool            `json:"compose_oneoff"`
	DetailsCollectedAt *time.Time      `json:"details_collected_at"`
	LastSeenAt         time.Time       `json:"last_seen_at"`
	RemovedAt          *time.Time      `json:"removed_at"`
	Stale              bool            `json:"stale"`
}

type NodeInput struct {
	Name           string            `json:"name"`
	IPAddress      *string           `json:"ip_address"`
	Provider       *string           `json:"provider"`
	Region         *string           `json:"region"`
	SSHHostAlias   *string           `json:"ssh_host_alias"`
	Environment    *string           `json:"environment"`
	Purpose        *string           `json:"purpose"`
	Owner          *string           `json:"owner"`
	Criticality    string            `json:"criticality"`
	ProtectionMode string            `json:"protection_mode"`
	ManualRoles    []string          `json:"manual_roles"`
	RoleOverrides  map[string]string `json:"role_overrides"`
}

type NodeRole struct {
	Key        string   `json:"key"`
	Label      string   `json:"label"`
	Source     string   `json:"source"`
	Confidence string   `json:"confidence"`
	State      string   `json:"state"`
	Evidence   []string `json:"evidence"`
}

type HostedResource struct {
	Category string `json:"category"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
}

type NodeImpact struct {
	Risk     string       `json:"risk"`
	Known    []ImpactItem `json:"known"`
	Unknowns []string     `json:"unknowns"`
}

type ImpactItem struct {
	Severity string `json:"severity"`
	Label    string `json:"label"`
	Evidence string `json:"evidence"`
}

type ResourceEvent struct {
	ResourceType string    `json:"resource_type"`
	ResourceName string    `json:"resource_name"`
	EventType    string    `json:"event_type"`
	Detail       string    `json:"detail"`
	OccurredAt   time.Time `json:"occurred_at"`
}

type SystemService struct {
	Name       string     `json:"name"`
	State      string     `json:"state"`
	LastSeenAt time.Time  `json:"last_seen_at"`
	RemovedAt  *time.Time `json:"removed_at"`
}

type IngressRoute struct {
	Source          string                   `json:"source"`
	Key             string                   `json:"key"`
	Instance        string                   `json:"instance"`
	ResourceID      *string                  `json:"resource_id,omitempty"`
	RouteID         string                   `json:"route_id"`
	Hostname        string                   `json:"hostname"`
	EntryPoint      string                   `json:"entrypoint"`
	TLSEnabled      bool                     `json:"tls_enabled"`
	TLS             *protocol.TLSProbeResult `json:"tls,omitempty"`
	DiscoveryStatus string                   `json:"discovery_status"`
	DiscoveryError  string                   `json:"discovery_error,omitempty"`
	Domains         []string                 `json:"domains"`
	Listeners       []string                 `json:"listeners"`
	Upstreams       []string                 `json:"upstreams"`
	Redirects       []string                 `json:"redirects"`
	LastSeenAt      time.Time                `json:"last_seen_at"`
	RemovedAt       *time.Time               `json:"removed_at"`
}

type Service struct {
	ID           string    `json:"id"`
	BusinessID   *string   `json:"business_id,omitempty"`
	BusinessSlug *string   `json:"business_slug,omitempty"`
	NodeID       string    `json:"node_id"`
	NodeName     string    `json:"node_name"`
	Name         string    `json:"name"`
	Slug         string    `json:"slug"`
	Type         string    `json:"type"`
	Version      *string   `json:"version"`
	Status       string    `json:"status"`
	RuntimeType  string    `json:"runtime_type"`
	RuntimeRef   *string   `json:"runtime_ref"`
	EndpointType string    `json:"endpoint_type"`
	EndpointHost string    `json:"endpoint_host"`
	EndpointPort int       `json:"endpoint_port"`
	InternalHost *string   `json:"internal_host"`
	InternalPort *int      `json:"internal_port"`
	Source       string    `json:"source"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type BusinessServiceLink struct {
	BusinessID   string    `json:"business_id"`
	BusinessSlug string    `json:"business_slug"`
	BusinessName string    `json:"business_name"`
	RelationType string    `json:"relation_type"`
	IsPrimary    bool      `json:"is_primary"`
	Note         *string   `json:"note,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type ServiceInput struct {
	BusinessID   *string `json:"business_id"`
	NodeID       string  `json:"node_id"`
	Name         string  `json:"name"`
	Slug         string  `json:"slug"`
	Type         string  `json:"type"`
	Version      *string `json:"version"`
	Status       string  `json:"status"`
	RuntimeType  string  `json:"runtime_type"`
	RuntimeRef   *string `json:"runtime_ref"`
	EndpointType string  `json:"endpoint_type"`
	EndpointHost string  `json:"endpoint_host"`
	EndpointPort int     `json:"endpoint_port"`
	InternalHost *string `json:"internal_host"`
	InternalPort *int    `json:"internal_port"`
}

const (
	ServiceTypeSSH      = "ssh"
	SSHServiceName      = "SSH"
	SSHServiceSlug      = "ssh"
	SSHServiceHost      = "127.0.0.1"
	SSHServicePort      = 22
	SSHServiceSource    = "builtin"
	SSHServiceDiscovery = "builtin:ssh"
)

// BuiltinSSHServiceInput returns the server-owned definition of the SSH
// capability exposed by every reporting Agent.
func BuiltinSSHServiceInput(nodeID string) ServiceInput {
	return ServiceInput{
		NodeID:       nodeID,
		Name:         SSHServiceName,
		Slug:         SSHServiceSlug,
		Type:         ServiceTypeSSH,
		Status:       "UNKNOWN",
		RuntimeType:  "systemd",
		EndpointType: "host",
		EndpointHost: SSHServiceHost,
		EndpointPort: SSHServicePort,
	}
}

type ServiceCandidate struct {
	ID                    string    `json:"id"`
	NodeID                string    `json:"node_id"`
	NodeName              string    `json:"node_name"`
	NodeProvider          *string   `json:"node_provider,omitempty"`
	DiscoveryKey          string    `json:"discovery_key"`
	SuggestedName         string    `json:"suggested_name"`
	Type                  string    `json:"type"`
	RuntimeType           string    `json:"runtime_type"`
	RuntimeRef            *string   `json:"runtime_ref"`
	EndpointType          string    `json:"endpoint_type"`
	EndpointHost          string    `json:"endpoint_host"`
	EndpointPort          int       `json:"endpoint_port"`
	InternalHost          *string   `json:"internal_host"`
	InternalPort          *int      `json:"internal_port"`
	Status                string    `json:"status"`
	State                 string    `json:"state"`
	ClassifiedComponentID *string   `json:"classified_component_id,omitempty"`
	FirstSeenAt           time.Time `json:"first_seen_at"`
	LastSeenAt            time.Time `json:"last_seen_at"`
}

type CandidateClassificationInput struct {
	Mode        string   `json:"mode"`
	ComponentID string   `json:"component_id"`
	Name        string   `json:"name"`
	Slug        string   `json:"slug"`
	Kind        string   `json:"kind"`
	BusinessIDs []string `json:"business_ids"`
}

type CLIToken struct {
	ID        string
	Name      string
	ExpiresAt time.Time
	User      User
}

type TunnelAuditInput struct {
	ServiceID     string `json:"service_id"`
	Transport     string `json:"transport_type"`
	LocalHost     string `json:"local_host"`
	LocalPort     int    `json:"local_port"`
	TargetHost    string `json:"target_host"`
	TargetPort    int    `json:"target_port"`
	ClientVersion string `json:"client_version"`
}

type Session struct {
	ID              string
	CSRFHash        string
	ExpiresAt       time.Time
	AuthenticatedAt time.Time
	StepUpAt        *time.Time
	StepUpFactor    *string
	User            User
}

type User struct {
	ID            string    `json:"id"`
	Username      string    `json:"username"`
	Email         string    `json:"email,omitempty"`
	Role          string    `json:"role"`
	Status        string    `json:"status"`
	WorkspaceID   string    `json:"workspace_id"`
	WorkspaceRole string    `json:"workspace_role,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type TunnelAudit struct {
	ID           string    `json:"id"`
	ResourceName string    `json:"resource_name"`
	Action       string    `json:"action"`
	Status       string    `json:"status"`
	UserName     string    `json:"user_name"`
	StartedAt    time.Time `json:"started_at"`
}

type NodeMetrics struct {
	NodeID             string          `json:"node_id"`
	CPUUsagePercent    *float64        `json:"cpu_usage_percent"`
	MemoryTotal        int64           `json:"memory_total"`
	MemoryAvailable    int64           `json:"memory_available"`
	MemoryUsed         int64           `json:"memory_used"`
	MemoryUsagePercent float64         `json:"memory_usage_percent"`
	Disks              []protocol.Disk `json:"disks"`
	Load1              float64         `json:"load_1"`
	Load5              float64         `json:"load_5"`
	Load15             float64         `json:"load_15"`
	UptimeSeconds      int64           `json:"uptime_seconds"`
	SampledAt          time.Time       `json:"sampled_at"`
	ReceivedAt         time.Time       `json:"received_at"`
	Stale              bool            `json:"stale"`
}
