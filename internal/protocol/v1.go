package protocol

import "time"

const Version = 1
const GatewayProtocol = "gateway/1"

type Heartbeat struct {
	ProtocolVersion int       `json:"protocol_version"`
	AgentVersion    string    `json:"agent_version"`
	SentAt          time.Time `json:"sent_at"`
}

type Report struct {
	ProtocolVersion int            `json:"protocol_version"`
	ReportID        string         `json:"report_id"`
	AgentVersion    string         `json:"agent_version"`
	SampledAt       time.Time      `json:"sampled_at"`
	System          SystemModule   `json:"system"`
	Metrics         MetricsModule  `json:"metrics"`
	Docker          DockerModule   `json:"docker"`
	Services        ServicesModule `json:"services"`
	Ingress         IngressModule  `json:"ingress"`
}

type ModuleState struct {
	Success   bool   `json:"success"`
	Complete  bool   `json:"complete"`
	ErrorCode string `json:"error_code,omitempty"`
}

type SystemModule struct {
	ModuleState
	Data *SystemInfo `json:"data,omitempty"`
}

type SystemInfo struct {
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	OSVersion    string `json:"os_version,omitempty"`
	Architecture string `json:"architecture"`
	CPUCores     int    `json:"cpu_cores"`
	MemoryTotal  int64  `json:"memory_total"`
}

// Inventory is low-frequency machine identity and local network evidence.
// It is deliberately separate from Heartbeat and from Controller-observed
// connection information.
type Inventory struct {
	Hostname            string             `json:"hostname"`
	MachineID           string             `json:"machine_id,omitempty"`
	OS                  string             `json:"os"`
	OSVersion           string             `json:"os_version,omitempty"`
	Architecture        string             `json:"architecture"`
	CPUCores            int                `json:"cpu_cores"`
	MemoryTotal         int64              `json:"memory_total"`
	Interfaces          []NetworkInterface `json:"interfaces"`
	PrimaryLocalAddress *NetworkAddress    `json:"primary_local_address,omitempty"`
}

type NetworkInterface struct {
	Name         string           `json:"name"`
	State        string           `json:"state,omitempty"`
	DefaultRoute bool             `json:"default_route"`
	Addresses    []NetworkAddress `json:"addresses"`
}

type NetworkAddress struct {
	Address string `json:"address"`
	Prefix  int    `json:"prefix"`
	Family  string `json:"family"`
}

type MetricsModule struct {
	ModuleState
	Data *Metrics `json:"data,omitempty"`
}

type Metrics struct {
	CPUUsagePercent    *float64 `json:"cpu_usage_percent"`
	MemoryTotal        int64    `json:"memory_total"`
	MemoryAvailable    int64    `json:"memory_available"`
	MemoryUsed         int64    `json:"memory_used"`
	MemoryUsagePercent float64  `json:"memory_usage_percent"`
	Disks              []Disk   `json:"disks"`
	Load1              float64  `json:"load_1"`
	Load5              float64  `json:"load_5"`
	Load15             float64  `json:"load_15"`
	UptimeSeconds      int64    `json:"uptime_seconds"`
}

type Disk struct {
	MountPoint   string  `json:"mount_point"`
	Filesystem   string  `json:"filesystem"`
	Total        int64   `json:"total"`
	Used         int64   `json:"used"`
	Available    int64   `json:"available"`
	UsagePercent float64 `json:"usage_percent"`
}

type DockerModule struct {
	ModuleState
	Data *DockerSnapshot `json:"data,omitempty"`
}

type DockerSnapshot struct {
	Containers []Container `json:"containers"`
	// SwarmServices is present only when this Agent can read a complete manager snapshot.
	SwarmServices []SwarmService `json:"swarm_services,omitempty"`
	SwarmComplete bool           `json:"swarm_complete,omitempty"`
}

type SwarmService struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Desired int    `json:"desired"`
	Running int    `json:"running"`
}

type ServicesModule struct {
	ModuleState
	Data *ServicesSnapshot `json:"data,omitempty"`
}

type ServicesSnapshot struct {
	Items           []SystemService   `json:"items"`
	HostTCP         []HostTCPEndpoint `json:"host_tcp,omitempty"`
	HostTCPComplete bool              `json:"host_tcp_complete,omitempty"`
}

// HostTCPEndpoint is a socket observed in the host network namespace. Inode
// changes give a new target identity when a listener is replaced.
type HostTCPEndpoint struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
	Inode   string `json:"inode"`
}

type SystemService struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

type IngressModule struct {
	ModuleState
	Data *IngressSnapshot `json:"data,omitempty"`
	// Sources carry independent completeness. Data remains for older Agents.
	Sources []IngressSource `json:"sources,omitempty"`
}

type IngressSource struct {
	Source    string         `json:"source"`
	Instance  string         `json:"instance"`
	Status    string         `json:"status"` // complete, partial, failed, unsupported
	ErrorCode string         `json:"error_code,omitempty"`
	Routes    []IngressRoute `json:"routes,omitempty"`
}

type IngressSnapshot struct {
	Routes []IngressRoute `json:"routes"`
}

// IngressRoute deliberately contains only connection metadata. Agents never
// send raw proxy configuration, headers, credentials, or TLS material.
type IngressRoute struct {
	Key        string          `json:"key"`
	Source     string          `json:"source"`
	Instance   string          `json:"instance,omitempty"`
	RouteID    string          `json:"route_id,omitempty"`
	Hostname   string          `json:"hostname,omitempty"`
	EntryPoint string          `json:"entrypoint,omitempty"`
	TLSEnabled bool            `json:"tls_enabled,omitempty"`
	TLS        *TLSProbeResult `json:"tls,omitempty"`
	Domains    []string        `json:"domains"`
	Listeners  []string        `json:"listeners"`
	Upstreams  []string        `json:"upstreams"`
	Redirects  []string        `json:"redirects,omitempty"`
}

type TLSProbeResult struct {
	Status         string     `json:"status"`
	ErrorCode      string     `json:"error_code,omitempty"`
	CheckedAt      time.Time  `json:"checked_at,omitzero"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	DaysRemaining  *int       `json:"days_remaining,omitempty"`
	ConnectAddress string     `json:"connect_address,omitempty"`
	NetworkView    string     `json:"network_view,omitempty"`
}

type Container struct {
	ContainerID       string        `json:"container_id"`
	Name              string        `json:"name"`
	Image             string        `json:"image"`
	ProxyKind         string        `json:"proxy_kind,omitempty"`
	ProxyConfigPath   string        `json:"proxy_config_path,omitempty"`
	State             string        `json:"state"`
	Status            string        `json:"status"`
	HealthStatus      string        `json:"health_status,omitempty"`
	CreatedAt         *time.Time    `json:"created_at,omitempty"`
	StartedAt         *time.Time    `json:"started_at,omitempty"`
	FinishedAt        *time.Time    `json:"finished_at,omitempty"`
	RestartCount      int           `json:"restart_count"`
	ExitCode          *int          `json:"exit_code,omitempty"`
	Ports             []Port        `json:"ports"`
	TCPEndpoints      []TCPEndpoint `json:"tcp_endpoints,omitempty"`
	EndpointScan      string        `json:"endpoint_scan,omitempty"`
	NetworkMode       string        `json:"network_mode,omitempty"`
	ComposeProject    string        `json:"compose_project,omitempty"`
	ComposeService    string        `json:"compose_service,omitempty"`
	ComposeNumber     string        `json:"compose_number,omitempty"`
	ComposeWorkingDir string        `json:"compose_working_dir,omitempty"`
	ComposeOneoff     bool          `json:"compose_oneoff"`
	SwarmServiceID    string        `json:"swarm_service_id,omitempty"`
	SwarmServiceName  string        `json:"swarm_service_name,omitempty"`
	SwarmTaskID       string        `json:"swarm_task_id,omitempty"`
	SwarmTaskName     string        `json:"swarm_task_name,omitempty"`
	RestartPolicy     string        `json:"restart_policy,omitempty"`
	NoderivoName      string        `json:"noderivo_name,omitempty"`
	NoderivoType      string        `json:"noderivo_type,omitempty"`
	DetailsComplete   bool          `json:"details_complete"`
}

// TCPEndpoint describes evidence, not a successful connection. The Agent
// never probes undisclosed ports; the Tunnel dial is the reachability check.
type TCPEndpoint struct {
	Port        int    `json:"port"`
	Source      string `json:"source"`
	Address     string `json:"address,omitempty"`
	WebProtocol string `json:"web_protocol,omitempty"`
}

type Port struct {
	Protocol      string `json:"protocol"`
	ContainerPort int    `json:"container_port"`
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      int    `json:"host_port,omitempty"`
}

const (
	ControlHeartbeat      = "HEARTBEAT"
	ControlInventory      = "INVENTORY"
	ControlOpenTunnel     = "OPEN_TUNNEL"
	ControlCloseTunnel    = "CLOSE_TUNNEL"
	ControlTunnelFailed   = "TUNNEL_FAILED"
	ControlUpgradeAgent   = "UPGRADE_AGENT"
	ControlUpgradeStatus  = "UPGRADE_STATUS"
	ControlRefreshReport  = "REFRESH_REPORT"
	ControlRefreshResult  = "REFRESH_RESULT"
	ControlServiceCommand = "SERVICE_COMMAND"
	ControlServiceResult  = "SERVICE_RESULT"
)

type ServiceEndpoint struct {
	Type            string `json:"type"`
	Host            string `json:"host,omitempty"`
	Port            int    `json:"port"`
	ContainerID     string `json:"container_id,omitempty"`
	RuntimeRef      string `json:"runtime_ref,omitempty"`
	HostSocketInode string `json:"host_socket_inode,omitempty"`
	// FallbackSocket is an operator-approved local path for this Docker
	// Resource. Only the Controller sets it; the Agent also requires an exact
	// local allowlist match before using it.
	FallbackSocket string `json:"fallback_socket,omitempty"`
}

type ControlMessage struct {
	// Optional OPEN_TUNNEL hint for Agent TCP acknowledgements only.
	StreamFIN       bool             `json:"stream_fin,omitempty"`
	WebTunnel       bool             `json:"web_tunnel,omitempty"`
	GatewayOrigin   string           `json:"gateway_origin,omitempty"`
	Type            string           `json:"type"`
	ProtocolVersion int              `json:"protocol_version"`
	AgentVersion    string           `json:"agent_version,omitempty"`
	SentAt          time.Time        `json:"sent_at,omitempty"`
	SessionID       string           `json:"session_id,omitempty"`
	ServiceID       string           `json:"service_id,omitempty"`
	Ticket          string           `json:"ticket,omitempty"`
	RelayURL        string           `json:"relay_url,omitempty"`
	Endpoint        *ServiceEndpoint `json:"endpoint,omitempty"`
	ErrorCode       string           `json:"error_code,omitempty"`
	TargetVersion   string           `json:"target_version,omitempty"`
	UpgradeStatus   string           `json:"upgrade_status,omitempty"`
	RequestID       string           `json:"request_id,omitempty"`
	Command         string           `json:"command,omitempty"`
	Output          string           `json:"output,omitempty"`
	Inventory       *Inventory       `json:"inventory,omitempty"`
}

type AgentReleaseArtifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type AgentReleaseManifest struct {
	Version      string               `json:"version"`
	Architecture string               `json:"architecture"`
	Agent        AgentReleaseArtifact `json:"agent"`
	Updater      AgentReleaseArtifact `json:"updater"`
}

type AgentUpgradeRequest struct {
	TargetVersion string    `json:"target_version"`
	RequestedAt   time.Time `json:"requested_at"`
}

type AgentUpgradeState struct {
	TargetVersion string    `json:"target_version"`
	Status        string    `json:"status"`
	ErrorCode     string    `json:"error_code,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}
