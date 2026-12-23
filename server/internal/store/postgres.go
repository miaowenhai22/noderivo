package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
)

type Postgres struct{ pool scopedPool }

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: scopedPool{raw: pool}} }

func (s *Postgres) CreateSession(ctx context.Context, sessionHash, csrfHash, userID string, expiresAt time.Time, checkedHash ...string) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO admin_sessions(session_hash, csrf_hash, user_id, expires_at, active_workspace_id) SELECT $1,$2,u.id,$4,(SELECT id FROM noderivo_user_workspace(u.id,NULL)) FROM users u WHERE u.id=$3 AND u.status='active' AND ($5::text[] IS NULL OR u.password_hash=ANY($5)) FOR SHARE OF u`, sessionHash, csrfHash, userID, expiresAt, checkedHash)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrInvalidCredentials
	}
	return err
}

func (s *Postgres) GetSession(ctx context.Context, hash string) (domain.Session, error) {
	var out domain.Session
	err := s.pool.readOne(ctx, `SELECT s.session_hash,s.csrf_hash,s.expires_at,s.authenticated_at,s.step_up_at,s.step_up_factor,u.id::text,u.username,u.role,u.status,
		coalesce(w.id::text,''),CASE WHEN w.owner_user_id=u.id THEN 'owner' WHEN w.id IS NOT NULL THEN 'member' ELSE '' END,u.created_at,u.updated_at
		FROM admin_sessions s JOIN users u ON u.id=s.user_id AND u.status='active'
		LEFT JOIN LATERAL noderivo_user_workspace(u.id,s.active_workspace_id) w ON true
		WHERE s.session_hash=$1 AND s.expires_at>now()`, hash).Scan(
		&out.ID, &out.CSRFHash, &out.ExpiresAt, &out.AuthenticatedAt, &out.StepUpAt, &out.StepUpFactor, &out.User.ID, &out.User.Username, &out.User.Role, &out.User.Status, &out.User.WorkspaceID, &out.User.WorkspaceRole, &out.User.CreatedAt, &out.User.UpdatedAt)
	return out, notFound(err)
}

func (s *Postgres) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE session_hash=$1`, hash)
	return err
}

func (s *Postgres) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE expires_at <= now()`)
	return err
}

const nodeColumns = `id::text,name,host(ip_address),provider,region,ssh_host_alias,environment,purpose,owner_name,criticality,protection_mode,manual_roles,role_overrides,hostname,os,os_version,architecture,cpu_cores,memory_total,last_seen_at,system_last_success_at,metrics_last_success_at,docker_last_success_at,docker_last_attempt_at,system_error_code,metrics_error_code,docker_error_code,agent_version,desired_agent_version,agent_upgrade_status,agent_upgrade_error,agent_upgrade_requested_at,agent_upgrade_completed_at,machine_id,network_interfaces,host(primary_local_address),network_observed_at,primary_local_changed_at,network_changed_at,host(observed_source_address),source_observed_at,source_changed_at,created_at,updated_at`

func scanNode(row pgx.Row) (domain.Node, error) {
	var n domain.Node
	var roleOverrides, networkInterfaces []byte
	var machineID, primaryAddress, sourceAddress *string
	var networkObservedAt, primaryChangedAt, networkChangedAt, sourceObservedAt, sourceChangedAt *time.Time
	if err := row.Scan(&n.ID, &n.Name, &n.IPAddress, &n.Provider, &n.Region, &n.SSHHostAlias, &n.Environment, &n.Purpose, &n.Owner, &n.Criticality, &n.ProtectionMode, &n.ManualRoles, &roleOverrides, &n.Hostname, &n.OS, &n.OSVersion, &n.Architecture, &n.CPUCores, &n.MemoryTotal, &n.LastSeenAt, &n.SystemLastSuccessAt, &n.MetricsLastSuccessAt, &n.DockerLastSuccessAt, &n.DockerLastAttemptAt, &n.SystemErrorCode, &n.MetricsErrorCode, &n.DockerErrorCode, &n.AgentVersion, &n.DesiredAgentVersion, &n.AgentUpgradeStatus, &n.AgentUpgradeError, &n.AgentUpgradeRequestedAt, &n.AgentUpgradeCompletedAt, &machineID, &networkInterfaces, &primaryAddress, &networkObservedAt, &primaryChangedAt, &networkChangedAt, &sourceAddress, &sourceObservedAt, &sourceChangedAt, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return domain.Node{}, notFound(err)
	}
	n.RoleOverrides = map[string]string{}
	if len(roleOverrides) > 0 {
		if err := json.Unmarshal(roleOverrides, &n.RoleOverrides); err != nil {
			return domain.Node{}, fmt.Errorf("decode node role overrides: %w", err)
		}
	}
	if n.ManualRoles == nil {
		n.ManualRoles = []string{}
	}
	n.LocalNetwork.Interfaces = []protocol.NetworkInterface{}
	if len(networkInterfaces) > 0 {
		if err := json.Unmarshal(networkInterfaces, &n.LocalNetwork.Interfaces); err != nil {
			return domain.Node{}, fmt.Errorf("decode network interfaces: %w", err)
		}
	}
	n.LocalNetwork.ObservedAt = networkObservedAt
	n.LocalNetwork.ChangedAt = primaryChangedAt
	n.LocalNetwork.SnapshotChangedAt = networkChangedAt
	if primaryAddress != nil {
		n.LocalNetwork.PrimaryAddress = findNetworkAddress(n.LocalNetwork.Interfaces, *primaryAddress)
	}
	n.Identity = domain.MachineIdentity{NodeID: n.ID, MachineID: machineID, Hostname: n.Hostname, OS: n.OS, OSVersion: n.OSVersion, Architecture: n.Architecture, AgentVersion: n.AgentVersion}
	if sourceAddress != nil && sourceObservedAt != nil && sourceChangedAt != nil {
		n.ObservedSource = &domain.NetworkObservation{Address: *sourceAddress, ObservedAt: *sourceObservedAt, ChangedAt: *sourceChangedAt}
	}
	n.Status = "UNKNOWN"
	return n, nil
}

func findNetworkAddress(interfaces []protocol.NetworkInterface, address string) *protocol.NetworkAddress {
	for _, item := range interfaces {
		for _, candidate := range item.Addresses {
			if candidate.Address == address {
				value := candidate
				return &value
			}
		}
	}
	value := protocol.NetworkAddress{Address: address, Family: "ipv6"}
	if net.ParseIP(address).To4() != nil {
		value.Family = "ipv4"
	}
	return &value
}

func (s *Postgres) ListNodes(ctx context.Context, limit, offset int) ([]domain.Node, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+nodeColumns+` FROM nodes ORDER BY name,id LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Node, 0)
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, n)
	}
	return result, rows.Err()
}

func (s *Postgres) GetNodeBySelector(ctx context.Context, selector string) (domain.Node, error) {
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE id::text=$1 OR name=$1`, selector).Scan(&count); err != nil || count != 1 {
		if err != nil {
			return domain.Node{}, err
		}
		return domain.Node{}, ErrNotFound
	}
	return scanNode(s.pool.QueryRow(ctx, `SELECT `+nodeColumns+` FROM nodes WHERE id::text=$1 OR name=$1`, selector))
}

func (s *Postgres) CreateNode(ctx context.Context, in domain.NodeInput) (domain.Node, error) {
	overrides, _ := json.Marshal(in.RoleOverrides)
	return scanNode(s.pool.QueryRow(ctx, `INSERT INTO nodes(name,ip_address,provider,region,ssh_host_alias,environment,purpose,owner_name,criticality,protection_mode,manual_roles,role_overrides) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING `+nodeColumns, in.Name, in.IPAddress, in.Provider, in.Region, in.SSHHostAlias, in.Environment, in.Purpose, in.Owner, in.Criticality, in.ProtectionMode, in.ManualRoles, overrides))
}

func (s *Postgres) GetNode(ctx context.Context, nodeID string) (domain.Node, error) {
	return scanNode(s.pool.QueryRow(ctx, `SELECT `+nodeColumns+` FROM nodes WHERE id=$1`, nodeID))
}

func (s *Postgres) GetNodeMetrics(ctx context.Context, nodeID string) (domain.NodeMetrics, error) {
	var out domain.NodeMetrics
	var disks []byte
	err := s.pool.QueryRow(ctx, `SELECT node_id::text,cpu_usage_percent,memory_total,memory_available,memory_used,memory_usage_percent,disks,load_1,load_5,load_15,uptime_seconds,sampled_at,received_at FROM node_metrics WHERE node_id=$1`, nodeID).Scan(&out.NodeID, &out.CPUUsagePercent, &out.MemoryTotal, &out.MemoryAvailable, &out.MemoryUsed, &out.MemoryUsagePercent, &disks, &out.Load1, &out.Load5, &out.Load15, &out.UptimeSeconds, &out.SampledAt, &out.ReceivedAt)
	if err != nil {
		return domain.NodeMetrics{}, notFound(err)
	}
	if err := json.Unmarshal(disks, &out.Disks); err != nil {
		return domain.NodeMetrics{}, fmt.Errorf("decode disks: %w", err)
	}
	return out, nil
}

func (s *Postgres) ListNodeComposeProjects(ctx context.Context, nodeID string) ([]domain.ComposeProject, error) {
	rows, err := s.pool.Query(ctx, `SELECT w.id::text,w.node_id::text,p.name,p.working_directory,
		count(cw.id) FILTER (WHERE NOT (c.compose_oneoff AND lower(c.state)='exited' AND coalesce(c.exit_code,0)=0))::int,count(cw.id) FILTER (WHERE lower(c.state)='running')::int,
		count(cw.id) FILTER (WHERE lower(c.health_status)='unhealthy')::int,w.last_seen_at,w.removed_at
		FROM workloads w JOIN compose_projects p ON p.workload_id=w.id
		LEFT JOIN containers c ON c.compose_project_id=w.id
		LEFT JOIN workloads cw ON cw.id=c.workload_id AND cw.removed_at IS NULL
		WHERE w.node_id=$1 AND w.removed_at IS NULL
		GROUP BY w.id,w.node_id,p.name,p.working_directory,w.last_seen_at,w.removed_at ORDER BY p.name`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ComposeProject, 0)
	for rows.Next() {
		var p domain.ComposeProject
		if err := rows.Scan(&p.ID, &p.NodeID, &p.Name, &p.WorkingDirectory, &p.ContainerCount, &p.RunningCount, &p.UnhealthyCount, &p.LastSeenAt, &p.RemovedAt); err != nil {
			return nil, err
		}
		p.Status = composeStatus(p.ContainerCount, p.RunningCount, p.UnhealthyCount)
		out = append(out, p)
	}
	return out, rows.Err()
}

const containerColumns = `w.id::text,w.node_id::text,n.name,c.container_id,w.name,c.image,c.state,c.status,c.health_status,c.container_created_at,c.started_at,c.finished_at,c.restart_count,c.exit_code,c.ports,c.compose_project_id::text,cp.name,c.compose_service,c.compose_oneoff,c.details_collected_at,w.last_seen_at,w.removed_at`

func scanContainer(row pgx.Row) (domain.Container, error) {
	var out domain.Container
	var ports []byte
	err := row.Scan(&out.ID, &out.NodeID, &out.NodeName, &out.ContainerID, &out.Name, &out.Image, &out.State, &out.Status, &out.HealthStatus, &out.ContainerCreatedAt, &out.StartedAt, &out.FinishedAt, &out.RestartCount, &out.ExitCode, &ports, &out.ComposeProjectID, &out.ComposeProject, &out.ComposeService, &out.ComposeOneoff, &out.DetailsCollectedAt, &out.LastSeenAt, &out.RemovedAt)
	if err != nil {
		return domain.Container{}, notFound(err)
	}
	if err := json.Unmarshal(ports, &out.Ports); err != nil {
		return domain.Container{}, fmt.Errorf("decode ports: %w", err)
	}
	if out.Ports == nil {
		out.Ports = []protocol.Port{}
	}
	return out, nil
}

func (s *Postgres) ListNodeContainers(ctx context.Context, nodeID string, limit, offset int) ([]domain.Container, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+containerColumns+` FROM workloads w JOIN containers c ON c.workload_id=w.id JOIN nodes n ON n.id=w.node_id LEFT JOIN compose_projects cp ON cp.workload_id=c.compose_project_id WHERE w.node_id=$1 AND w.removed_at IS NULL ORDER BY w.name,w.id LIMIT $2 OFFSET $3`, nodeID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Container, 0)
	for rows.Next() {
		container, err := scanContainer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, container)
	}
	return out, rows.Err()
}

func (s *Postgres) GetContainer(ctx context.Context, id string) (domain.Container, error) {
	return scanContainer(s.pool.QueryRow(ctx, `SELECT `+containerColumns+` FROM workloads w JOIN containers c ON c.workload_id=w.id JOIN nodes n ON n.id=w.node_id LEFT JOIN compose_projects cp ON cp.workload_id=c.compose_project_id WHERE w.id=$1 AND w.removed_at IS NULL`, id))
}

func (s *Postgres) ListNodeSystemServices(ctx context.Context, nodeID string) ([]domain.SystemService, error) {
	rows, err := s.pool.Query(ctx, `SELECT name,state,last_seen_at,removed_at FROM node_system_services WHERE node_id=$1 AND removed_at IS NULL ORDER BY name`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.SystemService, 0)
	for rows.Next() {
		var service domain.SystemService
		if err := rows.Scan(&service.Name, &service.State, &service.LastSeenAt, &service.RemovedAt); err != nil {
			return nil, err
		}
		out = append(out, service)
	}
	return out, rows.Err()
}

func (s *Postgres) ListNodeIngressRoutes(ctx context.Context, nodeID string) ([]domain.IngressRoute, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.source,r.route_key,r.source_instance,
		(SELECT CASE WHEN count(DISTINCT p.component_id)=1 THEN min(p.component_id::text) ELSE NULL END
		 FROM component_placements p WHERE p.node_id=r.node_id AND p.runtime_type='docker' AND p.runtime_ref=r.source_instance AND p.status='RUNNING'),
		r.route_id,r.hostname,r.entrypoint,
		CASE WHEN s.status IN ('complete','partial') AND r.last_seen_at >= s.last_attempt_at THEN 'current' ELSE 'stale' END,
		coalesce(s.error_code,''),r.tls_enabled,r.tls_status,r.tls_error_code,r.tls_checked_at,r.tls_expires_at,r.tls_days_remaining,r.tls_connect_address,r.tls_network_view,
		r.domains,r.listeners,r.upstreams,r.redirects,r.last_seen_at,r.removed_at
		FROM node_ingress_routes r LEFT JOIN node_ingress_sources s ON s.node_id=r.node_id AND s.source=r.source AND s.instance=r.source_instance
		WHERE r.node_id=$1 AND r.removed_at IS NULL ORDER BY r.source,r.route_key`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.IngressRoute, 0)
	for rows.Next() {
		var route domain.IngressRoute
		var domains, listeners, upstreams, redirects []byte
		var tlsStatus, tlsError, tlsAddress, tlsView string
		var checkedAt, expiresAt *time.Time
		var daysRemaining *int
		if err := rows.Scan(&route.Source, &route.Key, &route.Instance, &route.ResourceID, &route.RouteID, &route.Hostname, &route.EntryPoint, &route.DiscoveryStatus, &route.DiscoveryError,
			&route.TLSEnabled, &tlsStatus, &tlsError, &checkedAt, &expiresAt, &daysRemaining, &tlsAddress, &tlsView,
			&domains, &listeners, &upstreams, &redirects, &route.LastSeenAt, &route.RemovedAt); err != nil {
			return nil, err
		}
		if route.TLSEnabled || tlsStatus != "unknown" || tlsError != "" {
			route.TLS = &protocol.TLSProbeResult{Status: tlsStatus, ErrorCode: tlsError, ExpiresAt: expiresAt, DaysRemaining: daysRemaining, ConnectAddress: tlsAddress, NetworkView: tlsView}
			if checkedAt != nil {
				route.TLS.CheckedAt = *checkedAt
			}
		}
		if err := json.Unmarshal(domains, &route.Domains); err != nil {
			return nil, fmt.Errorf("decode ingress domains: %w", err)
		}
		if err := json.Unmarshal(listeners, &route.Listeners); err != nil {
			return nil, fmt.Errorf("decode ingress listeners: %w", err)
		}
		if err := json.Unmarshal(upstreams, &route.Upstreams); err != nil {
			return nil, fmt.Errorf("decode ingress upstreams: %w", err)
		}
		if err := json.Unmarshal(redirects, &route.Redirects); err != nil {
			return nil, fmt.Errorf("decode ingress redirects: %w", err)
		}
		out = append(out, route)
	}
	return out, rows.Err()
}

func (s *Postgres) ListBusinessGroupingRules(ctx context.Context) ([]domain.BusinessGroupingRule, error) {
	rows, err := s.pool.Query(ctx, `SELECT entry_key,business_id,name FROM business_grouping_rules ORDER BY entry_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.BusinessGroupingRule
	for rows.Next() {
		var rule domain.BusinessGroupingRule
		if err := rows.Scan(&rule.EntryKey, &rule.BusinessID, &rule.Name); err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

func (s *Postgres) UpsertBusinessGroupingRule(ctx context.Context, rule domain.BusinessGroupingRule) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO business_grouping_rules(entry_key,business_id,name,workspace_id)
		SELECT $1,$2,$3,b.workspace_id FROM businesses b WHERE b.id::text=$2
		ON CONFLICT(workspace_id,entry_key) DO UPDATE SET business_id=excluded.business_id,name=excluded.name,updated_at=now()`, rule.EntryKey, rule.BusinessID, rule.Name)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) DeleteBusinessGroupingRule(ctx context.Context, entryKey string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM business_grouping_rules WHERE entry_key=$1`, entryKey)
	return err
}

func (s *Postgres) ListNodeEvents(ctx context.Context, nodeID string, limit int) ([]domain.ResourceEvent, error) {
	rows, err := s.pool.Query(ctx, `SELECT resource_type,resource_name,event_type,detail,occurred_at FROM (
		SELECT kind AS resource_type,name AS resource_name,'DISCOVERED' AS event_type,'首次发现' AS detail,first_seen_at AS occurred_at FROM workloads WHERE node_id=$1
		UNION ALL SELECT kind,name,'REMOVED','已不再发现',removed_at FROM workloads WHERE node_id=$1 AND removed_at IS NOT NULL
		UNION ALL SELECT 'system_service',name,'DISCOVERED','systemd 服务开始运行',first_seen_at FROM node_system_services WHERE node_id=$1 AND name NOT LIKE 'user@%' AND name NOT LIKE 'session-%'
		UNION ALL SELECT 'system_service',name,'REMOVED','systemd 服务已停止或消失',removed_at FROM node_system_services WHERE node_id=$1 AND removed_at IS NOT NULL AND name NOT LIKE 'user@%' AND name NOT LIKE 'session-%'
		UNION ALL SELECT 'ingress',source||':'||coalesce(domains->>0,route_key),'DISCOVERED',array_to_string(ARRAY(SELECT jsonb_array_elements_text(domains)),', '),first_seen_at FROM node_ingress_routes WHERE node_id=$1
		UNION ALL SELECT 'ingress',source||':'||coalesce(domains->>0,route_key),'REMOVED','入口路由已消失',removed_at FROM node_ingress_routes WHERE node_id=$1 AND removed_at IS NOT NULL
		UNION ALL SELECT 'resource',c.name,'DISCOVERED',p.target_type||' · '||p.runtime_type,p.created_at
			FROM component_placements p JOIN components c ON c.id=p.component_id WHERE p.node_id=$1
		UNION ALL SELECT 'resource',c.name,'STOPPED',p.target_type||' 访问目标已停止',p.updated_at
			FROM component_placements p JOIN components c ON c.id=p.component_id WHERE p.node_id=$1 AND p.status='STOPPED'
		UNION ALL SELECT 'agent','Noderivo Agent','UPGRADE_REQUESTED',coalesce(from_version,'未知')||' → '||target_version,requested_at FROM agent_upgrade_audits WHERE node_id=$1
		UNION ALL SELECT 'agent','Noderivo Agent',status,coalesce(error_code,target_version),completed_at FROM agent_upgrade_audits WHERE node_id=$1 AND completed_at IS NOT NULL
	) events ORDER BY occurred_at DESC NULLS LAST LIMIT $2`, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ResourceEvent, 0)
	for rows.Next() {
		var event domain.ResourceEvent
		if err := rows.Scan(&event.ResourceType, &event.ResourceName, &event.EventType, &event.Detail, &event.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

const placementServiceColumns = `p.legacy_service_id::text,l.business_id::text,b.slug,p.node_id::text,n.name,
		c.name,CASE WHEN p.target_type='ssh' AND p.source='builtin' THEN 'ssh' ELSE c.slug END,p.target_type,p.target_version,p.status,p.runtime_type,p.runtime_ref,p.endpoint_type,
		p.endpoint_host,p.endpoint_port,p.internal_host,p.internal_port,
		CASE WHEN p.source='discovery' AND p.runtime_type='docker' THEN 'docker' WHEN p.source='discovery' AND p.runtime_type='systemd' THEN 'host' ELSE p.source END,p.created_at,p.updated_at`

const placementServiceJoins = ` FROM component_placements p JOIN components c ON c.id=p.component_id
		JOIN nodes n ON n.id=p.node_id
		LEFT JOIN business_component_links l ON l.component_id=c.id AND l.is_primary
		LEFT JOIN businesses b ON b.id=l.business_id`

func scanService(row pgx.Row) (domain.Service, error) {
	var service domain.Service
	err := row.Scan(&service.ID, &service.BusinessID, &service.BusinessSlug, &service.NodeID, &service.NodeName, &service.Name, &service.Slug, &service.Type, &service.Version, &service.Status, &service.RuntimeType, &service.RuntimeRef, &service.EndpointType, &service.EndpointHost, &service.EndpointPort, &service.InternalHost, &service.InternalPort, &service.Source, &service.CreatedAt, &service.UpdatedAt)
	return service, notFound(err)
}

// Discovery Services may be connected only while their current runtime ID
// still belongs to the same Node and the inventory says the container runs.
// The Agent performs a second Docker inspect immediately before dialing.
func (s *Postgres) ValidateDockerTunnelTarget(ctx context.Context, service domain.Service) error {
	if service.Source == "host" {
		var version string
		var fresh, gatewayCapable bool
		err := s.pool.QueryRow(ctx, `SELECT coalesce(n.agent_version,''), n.gateway_capable,
			p.status='RUNNING' AND c.archived_at IS NULL AND c.last_discovered_at > now()-interval '15 minutes'
			FROM component_placements p JOIN components c ON c.id=p.component_id JOIN nodes n ON n.id=p.node_id
			WHERE p.legacy_service_id=$1 AND p.node_id=$2 AND p.runtime_type='systemd'
			AND p.runtime_ref ~ '^socket:[0-9]+$' AND p.endpoint_type='host' AND p.endpoint_host IN ('127.0.0.1','::1')`, service.ID, service.NodeID).Scan(&version, &gatewayCapable, &fresh)
		if err != nil || !validHostSocket(fresh, gatewayCapable, version) {
			return ErrNotFound
		}
		return nil
	}
	if service.Source != "docker" {
		return nil
	}
	if service.RuntimeRef == nil || *service.RuntimeRef == "" {
		return ErrNotFound
	}
	var running bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM containers c JOIN workloads w ON w.id=c.workload_id
		WHERE w.node_id=$1 AND c.container_id=$2 AND w.removed_at IS NULL AND lower(c.state)='running'
	)`, service.NodeID, *service.RuntimeRef).Scan(&running)
	if err != nil {
		return err
	}
	if !running {
		return ErrNotFound
	}
	if service.EndpointType == "docker" {
		var mode, listen *string
		err := s.pool.QueryRow(ctx, `SELECT c.container_network_mode,c.listen_address FROM components c
			JOIN component_placements p ON p.component_id=c.id WHERE p.legacy_service_id=$1`, service.ID).Scan(&mode, &listen)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if mode != nil && (*mode == "host" || strings.HasPrefix(*mode, "container:")) {
			return ErrEndpointUnsupported
		}
		if listen != nil {
			ip := net.ParseIP(*listen)
			if ip != nil && ip.IsLoopback() {
				return ErrEndpointUnsupported
			}
		}
	}
	return nil
}

func validHostSocket(fresh, capable bool, version string) bool {
	return fresh && (capable || hostSocketAgentVersion(version))
}

func hostSocketAgentVersion(value string) bool {
	var major, minor, patch int
	if _, err := fmt.Sscanf(strings.TrimPrefix(value, "v"), "%d.%d.%d", &major, &minor, &patch); err != nil {
		return false
	}
	return major > 0 || minor > 2 || (minor == 2 && patch >= 31)
}

func (s *Postgres) ListServices(ctx context.Context, nodeID string) ([]domain.Service, error) {
	query := `SELECT ` + placementServiceColumns + placementServiceJoins
	args := []any{}
	if nodeID != "" {
		query += ` WHERE p.node_id=$1`
		args = append(args, nodeID)
	}
	query += ` ORDER BY n.name,c.name,p.id`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Service, 0)
	for rows.Next() {
		service, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, service)
	}
	return result, rows.Err()
}

func (s *Postgres) ListBusinesses(ctx context.Context) ([]domain.Business, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text,slug,name,description,created_at,updated_at FROM businesses ORDER BY name,slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Business, 0)
	for rows.Next() {
		var business domain.Business
		if err := rows.Scan(&business.ID, &business.Slug, &business.Name, &business.Description, &business.CreatedAt, &business.UpdatedAt); err != nil {
			return nil, err
		}
		result = append(result, business)
	}
	return result, rows.Err()
}

func (s *Postgres) ListBusinessSummaries(ctx context.Context) ([]domain.BusinessSummary, error) {
	rows, err := s.pool.Query(ctx, `SELECT b.id::text,b.slug,b.name,b.description,b.created_at,b.updated_at,
		count(c.id)::int,
		CASE WHEN count(c.id)=0 THEN 'UNKNOWN'
		     WHEN bool_and(c.status='RUNNING') THEN 'HEALTHY'
		     WHEN bool_or(c.status='RUNNING') THEN 'DEGRADED' ELSE 'OFFLINE' END
		FROM businesses b LEFT JOIN business_component_links l ON l.business_id=b.id
		LEFT JOIN components c ON c.id=l.component_id AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
		GROUP BY b.id ORDER BY b.name,b.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.BusinessSummary, 0)
	for rows.Next() {
		var item domain.BusinessSummary
		if err := rows.Scan(&item.ID, &item.Slug, &item.Name, &item.Description, &item.CreatedAt, &item.UpdatedAt, &item.ComponentCount, &item.Health); err != nil {
			return nil, err
		}
		item.ResourceCount = item.ComponentCount
		result = append(result, item)
	}
	return result, rows.Err()
}

const componentColumns = `c.id::text,c.slug,c.name,c.kind,c.status,c.source,c.legacy_service_id::text,c.archived_at,c.created_at,c.updated_at,c.favorite,c.hidden,c.auto_discovered,c.discovery_state,c.last_discovered_at,c.container_name,c.container_image,c.container_network_mode,c.compose_project,c.compose_service,c.tcp_port,c.service_hint,c.web_protocol,c.endpoint_source,c.endpoint_declared,c.endpoint_listening,c.listen_address,c.display_label,
 (c.auto_discovered AND c.kind='tcp' AND c.display_label='' AND NOT c.user_renamed AND NOT c.favorite
  AND c.access_policy_revision=1
  AND NOT EXISTS(SELECT 1 FROM resource_http_profiles hp WHERE hp.resource_id=c.id)
  AND NOT EXISTS(SELECT 1 FROM business_component_links bl WHERE bl.component_id=c.id)
  AND NOT EXISTS(SELECT 1 FROM service_candidates sc WHERE sc.classified_component_id=c.id AND sc.state='CLASSIFIED'))`

func scanComponent(row pgx.Row) (domain.Component, error) {
	var component domain.Component
	err := row.Scan(&component.ID, &component.Slug, &component.Name, &component.Kind, &component.Status, &component.Source, &component.LegacyServiceID, &component.ArchivedAt, &component.CreatedAt, &component.UpdatedAt, &component.Favorite, &component.Hidden, &component.AutoDiscovered, &component.DiscoveryState, &component.LastDiscoveredAt, &component.ContainerName, &component.ContainerImage, &component.ContainerNetworkMode, &component.ComposeProject, &component.ComposeService, &component.TCPPort, &component.ServiceHint, &component.WebProtocol, &component.EndpointSource, &component.EndpointDeclared, &component.EndpointListening, &component.ListenAddress, &component.DisplayLabel, &component.NeedsReview)
	return component, notFound(err)
}

func (s *Postgres) hydrateComponent(ctx context.Context, component *domain.Component) error {
	capRows, err := s.pool.Query(ctx, `SELECT id::text,component_id::text,type,status,legacy_service_id::text,created_at,updated_at FROM component_capabilities WHERE component_id=$1 ORDER BY type`, component.ID)
	if err != nil {
		return err
	}
	defer capRows.Close()
	component.Capabilities = make([]domain.ComponentCapability, 0)
	for capRows.Next() {
		var item domain.ComponentCapability
		if err := capRows.Scan(&item.ID, &item.ComponentID, &item.Type, &item.Status, &item.LegacyServiceID, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return err
		}
		component.Capabilities = append(component.Capabilities, item)
	}
	if err := capRows.Err(); err != nil {
		return err
	}
	placementRows, err := s.pool.Query(ctx, `SELECT p.id::text,p.component_id::text,p.node_id::text,n.name,n.last_seen_at,p.runtime_type,p.runtime_ref,p.endpoint_type,p.endpoint_host,p.endpoint_port,p.status,p.source,p.legacy_service_id::text,p.created_at,p.updated_at FROM component_placements p JOIN nodes n ON n.id=p.node_id WHERE p.component_id=$1 ORDER BY n.name,p.id`, component.ID)
	if err != nil {
		return err
	}
	defer placementRows.Close()
	component.Placements = make([]domain.ComponentPlacement, 0)
	for placementRows.Next() {
		var item domain.ComponentPlacement
		if err := placementRows.Scan(&item.ID, &item.ComponentID, &item.NodeID, &item.NodeName, &item.NodeLastSeenAt, &item.RuntimeType, &item.RuntimeRef, &item.EndpointType, &item.EndpointHost, &item.EndpointPort, &item.Status, &item.Source, &item.LegacyServiceID, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return err
		}
		component.Placements = append(component.Placements, item)
	}
	if err := placementRows.Err(); err != nil {
		return err
	}
	businessRows, err := s.pool.Query(ctx, `SELECT b.id::text,b.slug,b.name,b.description,b.created_at,b.updated_at FROM businesses b JOIN business_component_links l ON l.business_id=b.id WHERE l.component_id=$1 ORDER BY l.is_primary DESC,b.name,b.slug`, component.ID)
	if err != nil {
		return err
	}
	defer businessRows.Close()
	component.Businesses = make([]domain.Business, 0)
	for businessRows.Next() {
		var item domain.Business
		if err := businessRows.Scan(&item.ID, &item.Slug, &item.Name, &item.Description, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return err
		}
		component.Businesses = append(component.Businesses, item)
	}
	return businessRows.Err()
}

func (s *Postgres) ListBusinessComponents(ctx context.Context, businessID string) ([]domain.Component, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+componentColumns+` FROM components c JOIN business_component_links l ON l.component_id=c.id WHERE l.business_id=$1 AND c.managed_at IS NOT NULL AND c.archived_at IS NULL ORDER BY c.name,c.slug,c.id`, businessID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Component, 0)
	for rows.Next() {
		component, err := scanComponent(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, component)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range result {
		if err := s.hydrateComponent(ctx, &result[i]); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Postgres) GetComponent(ctx context.Context, id string) (domain.Component, error) {
	component, err := scanComponent(s.pool.QueryRow(ctx, `SELECT `+componentColumns+` FROM components c WHERE c.id=$1 AND c.managed_at IS NOT NULL AND c.archived_at IS NULL`, id))
	if err != nil {
		return domain.Component{}, err
	}
	err = s.hydrateComponent(ctx, &component)
	return component, err
}

func (s *Postgres) ResolveCapability(ctx context.Context, businessSelector, componentSelector, capabilityType string) (domain.CapabilityResolution, error) {
	business, err := s.GetBusinessBySlug(ctx, businessSelector)
	if err != nil {
		return domain.CapabilityResolution{}, err
	}
	var count int
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM components c JOIN business_component_links l ON l.component_id=c.id WHERE l.business_id=$1 AND c.managed_at IS NOT NULL AND c.archived_at IS NULL AND (c.slug=$2 OR c.name=$2)`, business.ID, componentSelector).Scan(&count)
	if err != nil {
		return domain.CapabilityResolution{}, err
	}
	if count != 1 {
		return domain.CapabilityResolution{}, ErrNotFound
	}
	component, err := scanComponent(s.pool.QueryRow(ctx, `SELECT `+componentColumns+` FROM components c JOIN business_component_links l ON l.component_id=c.id WHERE l.business_id=$1 AND c.managed_at IS NOT NULL AND c.archived_at IS NULL AND (c.slug=$2 OR c.name=$2)`, business.ID, componentSelector))
	if err != nil {
		return domain.CapabilityResolution{}, err
	}
	if err := s.hydrateComponent(ctx, &component); err != nil {
		return domain.CapabilityResolution{}, err
	}
	resolution := domain.CapabilityResolution{Business: business, Component: component}
	for _, capability := range component.Capabilities {
		if capability.Type == capabilityType {
			resolution.Capability = capability
			break
		}
	}
	if resolution.Capability.ID == "" || resolution.Capability.Status == "UNAVAILABLE" {
		return domain.CapabilityResolution{}, ErrNotFound
	}
	for _, placement := range component.Placements {
		if placement.LegacyServiceID == resolution.Capability.LegacyServiceID && (placement.Status == "RUNNING" || placement.Status == "UNKNOWN") {
			resolution.Placement = placement
			break
		}
	}
	if resolution.Placement.ID == "" {
		for _, placement := range component.Placements {
			if placement.Status == "RUNNING" || placement.Status == "UNKNOWN" {
				resolution.Placement = placement
				break
			}
		}
	}
	if resolution.Placement.ID == "" {
		return domain.CapabilityResolution{}, ErrNotFound
	}
	return resolution, nil
}

func (s *Postgres) ListResources(ctx context.Context, query, business, kind string, unassigned bool) ([]domain.Component, error) {
	statement := `SELECT ` + componentColumns + ` FROM components c WHERE c.managed_at IS NOT NULL AND c.archived_at IS NULL`
	args := make([]any, 0, 3)
	add := func(clause string, value any) {
		args = append(args, value)
		statement += fmt.Sprintf(clause, len(args))
	}
	if value := strings.TrimSpace(query); value != "" {
		add(` AND (c.name ILIKE '%%' || $%[1]d || '%%' OR c.slug ILIKE '%%' || $%[1]d || '%%')`, value)
	}
	if value := strings.TrimSpace(business); value != "" {
		add(` AND EXISTS (SELECT 1 FROM business_component_links l JOIN businesses b ON b.id=l.business_id WHERE l.component_id=c.id AND (b.id::text=$%[1]d OR b.slug=$%[1]d))`, value)
	}
	if value := strings.TrimSpace(kind); value != "" {
		add(` AND c.kind=$%d`, value)
	}
	if unassigned {
		statement += ` AND NOT EXISTS (SELECT 1 FROM business_component_links l WHERE l.component_id=c.id)`
	}
	statement += ` ORDER BY c.name,c.slug,c.id`
	rows, err := s.pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.Component, 0)
	for rows.Next() {
		item, err := scanComponent(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index := range items {
		if err := s.hydrateComponent(ctx, &items[index]); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (s *Postgres) GetResource(ctx context.Context, selector string) (domain.Component, error) {
	selector = strings.TrimSpace(selector)
	component, err := scanComponent(s.pool.QueryRow(ctx, `SELECT `+componentColumns+` FROM components c WHERE c.managed_at IS NOT NULL AND c.archived_at IS NULL AND (c.id::text=$1 OR c.slug=$1)`, selector))
	if err != nil {
		return domain.Component{}, err
	}
	err = s.hydrateComponent(ctx, &component)
	return component, err
}

func validateBusinessIDs(ctx context.Context, tx pgx.Tx, businessIDs []string) error {
	seen := make(map[string]bool, len(businessIDs))
	for _, businessID := range businessIDs {
		if businessID == "" || seen[businessID] {
			return fmt.Errorf("business ids must be non-empty and unique")
		}
		seen[businessID] = true
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM businesses WHERE id=ANY($1::uuid[])`, businessIDs).Scan(&count); err != nil {
		return err
	}
	if count != len(businessIDs) {
		return ErrNotFound
	}
	return nil
}

func replaceResourceBusinessesTx(ctx context.Context, tx pgx.Tx, resourceID string, businessIDs []string) error {
	if err := validateBusinessIDs(ctx, tx, businessIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM business_component_links WHERE component_id=$1`, resourceID); err != nil {
		return err
	}
	for index, businessID := range businessIDs {
		relation, isPrimary := "shared", false
		if index == 0 {
			relation, isPrimary = "owner", true
		}
		if _, err := tx.Exec(ctx, `INSERT INTO business_component_links(business_id,component_id,relation_type,is_primary) VALUES($1,$2,$3,$4)`, businessID, resourceID, relation, isPrimary); err != nil {
			return err
		}
	}
	return nil
}

func (s *Postgres) UpdateResource(ctx context.Context, id string, in domain.ResourceInput) (domain.Component, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Component{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lockedID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM components WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL FOR UPDATE`, id).Scan(&lockedID); err != nil {
		return domain.Component{}, notFound(err)
	}
	if err := validateBusinessIDs(ctx, tx, in.BusinessIDs); err != nil {
		return domain.Component{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE components SET name=$2,slug=$3,user_renamed=true,updated_at=now() WHERE id=$1`, id, in.Name, in.Slug); err != nil {
		return domain.Component{}, err
	}
	if err := replaceResourceBusinessesTx(ctx, tx, id, in.BusinessIDs); err != nil {
		return domain.Component{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Component{}, err
	}
	return s.GetResource(ctx, id)
}

func (s *Postgres) SetResourceLabel(ctx context.Context, id, label string) (domain.Component, error) {
	var updated string
	err := s.pool.QueryRow(ctx, `UPDATE components SET display_label=$2,updated_at=now()
 WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL RETURNING id::text`, id, label).Scan(&updated)
	if err != nil {
		return domain.Component{}, notFound(err)
	}
	return s.GetResource(ctx, updated)
}

func (s *Postgres) SetResourceFlags(ctx context.Context, id string, favorite, hidden *bool) (domain.Component, error) {
	var updatedID string
	err := s.pool.QueryRow(ctx, `UPDATE components SET favorite=COALESCE($2,favorite),hidden=COALESCE($3,hidden),updated_at=now()
		WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL RETURNING id::text`, id, favorite, hidden).Scan(&updatedID)
	if err != nil {
		return domain.Component{}, notFound(err)
	}
	return s.GetResource(ctx, updatedID)
}

func (s *Postgres) ReplaceResourceBusinesses(ctx context.Context, id string, businessIDs []string) (domain.Component, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Component{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lockedID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM components WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL FOR UPDATE`, id).Scan(&lockedID); err != nil {
		return domain.Component{}, notFound(err)
	}
	if err := replaceResourceBusinessesTx(ctx, tx, id, businessIDs); err != nil {
		return domain.Component{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Component{}, err
	}
	return s.GetResource(ctx, id)
}

// SetResourceBusiness changes only the named link, retaining unrelated links and their metadata.
func (s *Postgres) SetResourceBusiness(ctx context.Context, id, businessID string, linked bool) (domain.Component, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Component{}, err
	}
	defer tx.Rollback(ctx)
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM components WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL FOR UPDATE`, id).Scan(&locked); err != nil {
		return domain.Component{}, notFound(err)
	}
	if err := validateBusinessIDs(ctx, tx, []string{businessID}); err != nil {
		return domain.Component{}, err
	}
	if linked {
		_, err = tx.Exec(ctx, `INSERT INTO business_component_links(component_id,business_id,is_primary,relation_type)
			SELECT $1,$2,first_link,CASE WHEN first_link THEN 'owner' ELSE 'shared' END
			FROM (SELECT NOT EXISTS(SELECT 1 FROM business_component_links WHERE component_id=$1) AS first_link) links
			ON CONFLICT (business_id,component_id) DO NOTHING`, id, businessID)
	} else {
		var removedPrimary bool
		err = tx.QueryRow(ctx, `DELETE FROM business_component_links WHERE component_id=$1 AND business_id=$2 RETURNING is_primary`, id, businessID).Scan(&removedPrimary)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		if err == nil && removedPrimary {
			_, err = tx.Exec(ctx, `UPDATE business_component_links SET is_primary=true,relation_type='owner',updated_at=now()
				WHERE component_id=$1 AND business_id=(SELECT business_id FROM business_component_links WHERE component_id=$1 ORDER BY created_at,business_id LIMIT 1)`, id)
		}
	}
	if err != nil {
		return domain.Component{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Component{}, err
	}
	return s.GetResource(ctx, id)
}

func (s *Postgres) ArchiveResource(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var autoDiscovered bool
	if err := tx.QueryRow(ctx, `SELECT auto_discovered FROM components WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL FOR UPDATE`, id).Scan(&autoDiscovered); err != nil {
		return notFound(err)
	}
	if autoDiscovered {
		return ErrAutoResourceArchive
	}
	if _, err := tx.Exec(ctx, `DELETE FROM business_component_links WHERE component_id=$1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE service_candidates SET state='PENDING',classified_component_id=NULL,classified_at=NULL,ignored_at=NULL WHERE classified_component_id=$1 AND state='CLASSIFIED'`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE components SET managed_at=NULL,archived_at=now(),updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) UpdateBusiness(ctx context.Context, slug string, in domain.BusinessInput) (domain.Business, error) {
	var business domain.Business
	err := s.pool.QueryRow(ctx, `UPDATE businesses SET slug=$2,name=$3,description=$4,updated_at=now() WHERE slug=$1 RETURNING id::text,slug,name,description,created_at,updated_at`, slug, in.Slug, in.Name, in.Description).Scan(&business.ID, &business.Slug, &business.Name, &business.Description, &business.CreatedAt, &business.UpdatedAt)
	return business, notFound(err)
}

func (s *Postgres) DeleteBusiness(ctx context.Context, slug string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM businesses WHERE slug=$1 FOR UPDATE`, slug).Scan(&id); err != nil {
		return notFound(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM businesses WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) RestoreServiceCandidate(ctx context.Context, id string) (domain.ServiceCandidate, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE service_candidates SET state='PENDING',ignored_at=NULL WHERE id=$1 AND state='IGNORED'`, id)
	if err != nil {
		return domain.ServiceCandidate{}, err
	}
	if tag.RowsAffected() == 0 {
		return domain.ServiceCandidate{}, ErrCandidateFinalized
	}
	return s.GetServiceCandidate(ctx, id)
}

func (s *Postgres) ResolveResourceCapability(ctx context.Context, businessSelector, resourceSelector, capabilityType string) (domain.CapabilityResolution, error) {
	component, err := s.GetResource(ctx, resourceSelector)
	if err != nil {
		return domain.CapabilityResolution{}, err
	}
	resolution := domain.CapabilityResolution{Component: component}
	if businessSelector != "" {
		business, err := s.GetBusinessBySlug(ctx, businessSelector)
		if err != nil {
			return domain.CapabilityResolution{}, err
		}
		var linked bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM business_component_links WHERE business_id=$1 AND component_id=$2)`, business.ID, component.ID).Scan(&linked); err != nil {
			return domain.CapabilityResolution{}, err
		}
		if !linked {
			return domain.CapabilityResolution{}, ErrNotFound
		}
		resolution.Business = business
	}
	for _, capability := range component.Capabilities {
		if capability.Type == capabilityType && capability.Status != "UNAVAILABLE" {
			resolution.Capability = capability
			break
		}
	}
	if resolution.Capability.ID == "" {
		return domain.CapabilityResolution{}, ErrNotFound
	}
	for _, placement := range component.Placements {
		if placement.LegacyServiceID == resolution.Capability.LegacyServiceID && (placement.Status == "RUNNING" || placement.Status == "UNKNOWN") {
			resolution.Placement = placement
			break
		}
	}
	if resolution.Placement.ID == "" {
		for _, placement := range component.Placements {
			if placement.Status == "RUNNING" || placement.Status == "UNKNOWN" {
				resolution.Placement = placement
				break
			}
		}
	}
	if resolution.Placement.ID == "" {
		return domain.CapabilityResolution{}, ErrNotFound
	}
	return resolution, nil
}

func (s *Postgres) CreateBusiness(ctx context.Context, in domain.BusinessInput) (domain.Business, error) {
	var business domain.Business
	err := s.pool.QueryRow(ctx, `INSERT INTO businesses(slug,name,description) VALUES($1,$2,$3) RETURNING id::text,slug,name,description,created_at,updated_at`, in.Slug, in.Name, in.Description).Scan(&business.ID, &business.Slug, &business.Name, &business.Description, &business.CreatedAt, &business.UpdatedAt)
	return business, err
}

func (s *Postgres) GetBusinessBySlug(ctx context.Context, slug string) (domain.Business, error) {
	var business domain.Business
	err := s.pool.QueryRow(ctx, `SELECT id::text,slug,name,description,created_at,updated_at FROM businesses WHERE slug=$1`, slug).Scan(&business.ID, &business.Slug, &business.Name, &business.Description, &business.CreatedAt, &business.UpdatedAt)
	return business, notFound(err)
}

func (s *Postgres) ListBusinessServices(ctx context.Context, businessID string) ([]domain.Service, error) {
	query := `SELECT ` + placementServiceColumns + placementServiceJoins + ` WHERE EXISTS (SELECT 1 FROM business_component_links link WHERE link.component_id=c.id AND link.business_id=$1) ORDER BY c.name,p.id`
	rows, err := s.pool.Query(ctx, query, businessID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Service, 0)
	for rows.Next() {
		service, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, service)
	}
	return result, rows.Err()
}

func (s *Postgres) ListServiceBusinessLinks(ctx context.Context, serviceID string) ([]domain.BusinessServiceLink, error) {
	rows, err := s.pool.Query(ctx, `SELECT b.id::text,b.slug,b.name,l.relation_type,l.is_primary,l.note,l.created_at,l.updated_at FROM business_component_links l JOIN businesses b ON b.id=l.business_id JOIN component_placements p ON p.component_id=l.component_id WHERE p.legacy_service_id=$1 ORDER BY l.is_primary DESC,b.name,b.slug`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.BusinessServiceLink, 0)
	for rows.Next() {
		var link domain.BusinessServiceLink
		if err := rows.Scan(&link.BusinessID, &link.BusinessSlug, &link.BusinessName, &link.RelationType, &link.IsPrimary, &link.Note, &link.CreatedAt, &link.UpdatedAt); err != nil {
			return nil, err
		}
		result = append(result, link)
	}
	return result, rows.Err()
}

func (s *Postgres) ReplaceServiceBusinessLinks(ctx context.Context, serviceID string, links []domain.BusinessServiceLink) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var resourceID string
	if err := tx.QueryRow(ctx, `SELECT component_id::text FROM component_placements WHERE legacy_service_id=$1 FOR UPDATE`, serviceID).Scan(&resourceID); err != nil {
		return notFound(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM business_component_links WHERE component_id=$1`, resourceID); err != nil {
		return err
	}
	primarySeen := false
	for _, link := range links {
		relation := strings.TrimSpace(link.RelationType)
		if relation != "owner" && relation != "shared" && relation != "dependency" {
			relation = "shared"
		}
		if link.IsPrimary {
			if primarySeen {
				return fmt.Errorf("service must have at most one primary business")
			}
			primarySeen = true
			relation = "owner"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO business_component_links(business_id,component_id,relation_type,is_primary,note) VALUES($1,$2,$3,$4,$5)`, link.BusinessID, resourceID, relation, link.IsPrimary, link.Note); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Postgres) ListServiceCandidates(ctx context.Context, state string) ([]domain.ServiceCandidate, error) {
	query := `SELECT c.id::text,c.node_id::text,n.name,n.provider,c.discovery_key,c.suggested_name,c.type,c.runtime_type,c.runtime_ref,c.endpoint_type,c.endpoint_host,c.endpoint_port,c.internal_host,c.internal_port,c.status,c.state,c.classified_component_id::text,c.first_seen_at,c.last_seen_at FROM service_candidates c JOIN nodes n ON n.id=c.node_id`
	args := []any{}
	if state != "" {
		query += ` WHERE c.state=$1`
		args = append(args, state)
	}
	query += ` ORDER BY c.last_seen_at DESC,c.suggested_name`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.ServiceCandidate, 0)
	for rows.Next() {
		item, err := scanServiceCandidate(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func scanServiceCandidate(row pgx.Row) (domain.ServiceCandidate, error) {
	var item domain.ServiceCandidate
	err := row.Scan(&item.ID, &item.NodeID, &item.NodeName, &item.NodeProvider, &item.DiscoveryKey, &item.SuggestedName, &item.Type, &item.RuntimeType, &item.RuntimeRef, &item.EndpointType, &item.EndpointHost, &item.EndpointPort, &item.InternalHost, &item.InternalPort, &item.Status, &item.State, &item.ClassifiedComponentID, &item.FirstSeenAt, &item.LastSeenAt)
	return item, notFound(err)
}

func (s *Postgres) GetServiceCandidate(ctx context.Context, id string) (domain.ServiceCandidate, error) {
	return scanServiceCandidate(s.pool.QueryRow(ctx, `SELECT c.id::text,c.node_id::text,n.name,n.provider,c.discovery_key,c.suggested_name,c.type,c.runtime_type,c.runtime_ref,c.endpoint_type,c.endpoint_host,c.endpoint_port,c.internal_host,c.internal_port,c.status,c.state,c.classified_component_id::text,c.first_seen_at,c.last_seen_at FROM service_candidates c JOIN nodes n ON n.id=c.node_id WHERE c.id=$1`, id))
}

func (s *Postgres) ClassifyServiceCandidate(ctx context.Context, id string, in domain.CandidateClassificationInput) (domain.Component, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Component{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var state, candidateType, nodeID, discoveryKey, workspaceID string
	var lastSeenAt time.Time
	var runtimeType, endpointType, endpointHost, candidateStatus string
	var endpointPort int
	var runtimeRef, internalHost *string
	var internalPort *int
	if err := tx.QueryRow(ctx, `SELECT state,type,node_id::text,discovery_key,workspace_id::text,
		runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,internal_host,internal_port,status,last_seen_at
		FROM service_candidates WHERE id=$1 FOR UPDATE`, id).Scan(&state, &candidateType, &nodeID, &discoveryKey, &workspaceID,
		&runtimeType, &runtimeRef, &endpointType, &endpointHost, &endpointPort, &internalHost, &internalPort, &candidateStatus, &lastSeenAt); err != nil {
		return domain.Component{}, notFound(err)
	}
	if state != "PENDING" {
		return domain.Component{}, ErrCandidateFinalized
	}
	if lastSeenAt.Before(time.Now().Add(-15 * time.Minute)) {
		return domain.Component{}, ErrCandidateStale
	}
	if err := validateBusinessIDs(ctx, tx, in.BusinessIDs); err != nil {
		return domain.Component{}, err
	}
	var targetID, currentResourceID string
	err = tx.QueryRow(ctx, `SELECT legacy_service_id::text,component_id::text FROM component_placements
		WHERE node_id=$1 AND discovery_key=$2 FOR UPDATE`, nodeID, discoveryKey).Scan(&targetID, &currentResourceID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.Component{}, err
	}
	var componentID string
	switch in.Mode {
	case "new":
		if in.Kind != candidateType {
			return domain.Component{}, fmt.Errorf("candidate and Resource kinds differ")
		}
		if currentResourceID == "" {
			err = tx.QueryRow(ctx, `INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at)
				VALUES(gen_random_uuid(),$1,$2,$3,$4,'discovery',gen_random_uuid(),$5,now()) RETURNING id::text`, in.Slug, in.Name, in.Kind, candidateStatus, workspaceID).Scan(&componentID)
			if err != nil {
				return domain.Component{}, err
			}
		} else {
			componentID = currentResourceID
			if _, err := tx.Exec(ctx, `UPDATE components SET name=$2,slug=$3,kind=$4,managed_at=now(),archived_at=NULL,updated_at=now()
				WHERE id=$1`, componentID, in.Name, in.Slug, in.Kind); err != nil {
				return domain.Component{}, err
			}
		}
	case "existing":
		componentID = in.ComponentID
		var kind string
		// An automatically archived Resource remains managed. An Owner may
		// explicitly attach fresh evidence to that identity; a manually removed
		// Resource has managed_at=NULL and cannot be restored this way.
		if err := tx.QueryRow(ctx, `SELECT kind FROM components WHERE id=$1 AND workspace_id=$2 AND managed_at IS NOT NULL
			AND (archived_at IS NULL OR discovery_state='MISSING') FOR UPDATE`, componentID, workspaceID).Scan(&kind); err != nil {
			return domain.Component{}, notFound(err)
		}
		if kind != candidateType {
			return domain.Component{}, fmt.Errorf("candidate and component kinds differ")
		}
		var conflicting int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM component_placements WHERE component_id=$1 AND legacy_service_id IS DISTINCT FROM nullif($2::text,'')::uuid
			AND node_id=$3 AND runtime_type=$4 AND runtime_ref IS NOT DISTINCT FROM $5`, componentID, targetID, nodeID, runtimeType, runtimeRef).Scan(&conflicting); err != nil {
			return domain.Component{}, err
		}
		if conflicting != 0 {
			return domain.Component{}, fmt.Errorf("component already has this placement")
		}
	default:
		return domain.Component{}, fmt.Errorf("unsupported classification mode")
	}
	if targetID == "" {
		err = tx.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&targetID)
		if err != nil {
			return domain.Component{}, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO component_placements
			(component_id,node_id,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type,discovery_key,internal_host,internal_port)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,'discovery',$9,$10,$11,$12,$13)`, componentID, nodeID, runtimeType, runtimeRef, endpointType, endpointHost, endpointPort, candidateStatus, targetID, candidateType, discoveryKey, internalHost, internalPort)
	} else if currentResourceID != componentID {
		_, err = tx.Exec(ctx, `UPDATE component_placements SET component_id=$2,updated_at=now() WHERE legacy_service_id=$1`, targetID, componentID)
	}
	if err == nil && in.Mode == "existing" {
		_, err = tx.Exec(ctx, `UPDATE components SET archived_at=NULL,discovery_state='CURRENT',updated_at=now() WHERE id=$1 AND managed_at IS NOT NULL`, componentID)
	}
	if err != nil {
		return domain.Component{}, err
	}
	if in.Mode == "new" {
		if _, err := tx.Exec(ctx, `UPDATE components SET legacy_service_id=$2 WHERE id=$1`, componentID, targetID); err != nil {
			return domain.Component{}, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id)
		VALUES($1,$2,CASE WHEN $3 IN ('RUNNING','UNKNOWN') THEN 'AVAILABLE' ELSE 'UNAVAILABLE' END,$4)
		ON CONFLICT(component_id,type) DO UPDATE SET status=EXCLUDED.status,updated_at=now()`, componentID, candidateType, candidateStatus, targetID); err != nil {
		return domain.Component{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE service_candidates SET state='CLASSIFIED',classified_component_id=$2,classified_at=now(),ignored_at=NULL WHERE id=$1`, id, componentID); err != nil {
		return domain.Component{}, err
	}
	if currentResourceID != "" && currentResourceID != componentID {
		if _, err := tx.Exec(ctx, `DELETE FROM components WHERE id=$1 AND managed_at IS NULL
			AND NOT EXISTS(SELECT 1 FROM component_placements WHERE component_id=$1)`, currentResourceID); err != nil {
			return domain.Component{}, err
		}
	}
	if err := replaceResourceBusinessesTx(ctx, tx, componentID, in.BusinessIDs); err != nil {
		return domain.Component{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Component{}, err
	}
	return s.GetComponent(ctx, componentID)
}

func (s *Postgres) IgnoreServiceCandidate(ctx context.Context, id string) (domain.ServiceCandidate, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE service_candidates SET state='IGNORED',ignored_at=now() WHERE id=$1 AND state='PENDING'`, id)
	if err != nil {
		return domain.ServiceCandidate{}, err
	}
	if tag.RowsAffected() == 0 {
		var state string
		if err := s.pool.QueryRow(ctx, `SELECT state FROM service_candidates WHERE id=$1`, id).Scan(&state); err != nil {
			return domain.ServiceCandidate{}, notFound(err)
		}
		return domain.ServiceCandidate{}, ErrCandidateFinalized
	}
	return s.GetServiceCandidate(ctx, id)
}

func (s *Postgres) CreateService(ctx context.Context, in domain.ServiceInput) (domain.Service, error) {
	source := "manual"
	if in.Type == domain.ServiceTypeSSH {
		in = domain.BuiltinSSHServiceInput(in.NodeID)
		source = domain.SSHServiceSource
	}
	if in.Slug == "" {
		in.Slug = slugForService(in.Name)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Service{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	if err := tx.QueryRow(ctx, `WITH new_id AS (SELECT gen_random_uuid() AS id)
		INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at)
		SELECT new_id.id,$2,$3,$4,$5,$6,new_id.id,n.workspace_id,
			CASE WHEN $6='builtin' THEN now() ELSE NULL END
		FROM new_id,nodes n WHERE n.id=$1 RETURNING id::text`, in.NodeID, in.Slug, in.Name, in.Type, in.Status, source).Scan(&id); err != nil {
		return domain.Service{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO component_placements(component_id,node_id,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type,target_version,internal_host,internal_port)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$1,$10,$11,$12,$13)`, id, in.NodeID, in.RuntimeType, in.RuntimeRef, in.EndpointType, in.EndpointHost, in.EndpointPort, in.Status, source, in.Type, in.Version, in.InternalHost, in.InternalPort); err != nil {
		return domain.Service{}, err
	}
	if in.Type == "ssh" || in.Type == "postgres" {
		if _, err := tx.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id) VALUES($1,$2,CASE WHEN $3 IN ('RUNNING','UNKNOWN') THEN 'AVAILABLE' ELSE 'UNAVAILABLE' END,$1)`, id, in.Type, in.Status); err != nil {
			return domain.Service{}, err
		}
	}
	if in.BusinessID != nil {
		if _, err := tx.Exec(ctx, `INSERT INTO business_component_links(business_id,component_id,relation_type,is_primary) VALUES($1,$2,'owner',true)`, *in.BusinessID, id); err != nil {
			return domain.Service{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Service{}, err
	}
	return s.GetService(ctx, id)
}

func slugForService(name string) string {
	value := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	dash := false
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	result := strings.Trim(b.String(), "-")
	if result == "" {
		result = "service"
	}
	if len(result) > 63 {
		result = strings.Trim(result[:63], "-")
	}
	return result
}

func (s *Postgres) GetService(ctx context.Context, id string) (domain.Service, error) {
	// During Service storage retirement, the transport read follows the
	// Resource's current Placement. Discovery still mirrors metadata here.
	return scanService(s.pool.QueryRow(ctx, `SELECT `+placementServiceColumns+placementServiceJoins+` WHERE p.legacy_service_id=$1`, id))
}

func (s *Postgres) UpdateService(ctx context.Context, id string, in domain.ServiceInput) (domain.Service, error) {
	var currentType, currentNodeID string
	if err := s.pool.QueryRow(ctx, `SELECT target_type,node_id::text FROM component_placements WHERE legacy_service_id=$1`, id).Scan(&currentType, &currentNodeID); err != nil {
		return domain.Service{}, notFound(err)
	}
	if currentType == domain.ServiceTypeSSH {
		if in.Type != domain.ServiceTypeSSH || in.NodeID != currentNodeID {
			return domain.Service{}, ErrImmutableService
		}
		in = domain.BuiltinSSHServiceInput(currentNodeID)
	}
	if in.Type == domain.ServiceTypeSSH {
		in = domain.BuiltinSSHServiceInput(in.NodeID)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Service{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var resourceID string
	if err := tx.QueryRow(ctx, `UPDATE component_placements SET node_id=$2,target_type=$3,target_version=$4,status=$5,runtime_type=$6,runtime_ref=$7,endpoint_type=$8,endpoint_host=$9,endpoint_port=$10,internal_host=$11,internal_port=$12,updated_at=now() WHERE legacy_service_id=$1 RETURNING component_id::text`, id, in.NodeID, in.Type, in.Version, in.Status, in.RuntimeType, in.RuntimeRef, in.EndpointType, in.EndpointHost, in.EndpointPort, in.InternalHost, in.InternalPort).Scan(&resourceID); err != nil {
		return domain.Service{}, notFound(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE components SET name=$2,slug=$3,kind=$4,status=$5,updated_at=now() WHERE id=$1`, resourceID, in.Name, in.Slug, in.Type, in.Status); err != nil {
		return domain.Service{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM business_component_links WHERE component_id=$1`, resourceID); err != nil {
		return domain.Service{}, err
	}
	if in.BusinessID != nil {
		if _, err := tx.Exec(ctx, `INSERT INTO business_component_links(business_id,component_id,relation_type,is_primary) VALUES($1,$2,'owner',true)`, *in.BusinessID, resourceID); err != nil {
			return domain.Service{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Service{}, err
	}
	return s.GetService(ctx, id)
}

func (s *Postgres) DeleteService(ctx context.Context, id string) error {
	var serviceType string
	if err := s.pool.QueryRow(ctx, `SELECT target_type FROM component_placements WHERE legacy_service_id=$1`, id).Scan(&serviceType); err != nil {
		return notFound(err)
	}
	if serviceType == domain.ServiceTypeSSH {
		return ErrImmutableService
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM component_placements WHERE legacy_service_id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) GetServiceBySelector(ctx context.Context, selector string) (domain.Service, error) {
	if device, ok := strings.CutSuffix(selector, ":ssh"); ok {
		if device == "" || strings.Contains(device, ":") {
			return domain.Service{}, ErrNotFound
		}
		var count int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM component_placements p JOIN nodes n ON n.id=p.node_id
			WHERE (n.id::text=$1 OR n.name=$1) AND p.target_type='ssh' AND p.source='builtin'`, device).Scan(&count); err != nil || count != 1 {
			if err != nil {
				return domain.Service{}, err
			}
			return domain.Service{}, ErrNotFound
		}
		return scanService(s.pool.QueryRow(ctx, `SELECT `+placementServiceColumns+placementServiceJoins+`
			WHERE (n.id::text=$1 OR n.name=$1) AND p.target_type='ssh' AND p.source='builtin'`, device))
	}
	if strings.Contains(selector, "/") {
		parts := strings.SplitN(selector, "/", 2)
		service, err := scanService(s.pool.QueryRow(ctx, `SELECT `+placementServiceColumns+placementServiceJoins+` WHERE EXISTS (SELECT 1 FROM business_component_links link JOIN businesses business ON business.id=link.business_id WHERE link.component_id=c.id AND business.slug=$1) AND (c.slug=$2 OR c.name=$2)`, parts[0], parts[1]))
		if err == nil {
			return service, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return domain.Service{}, err
		}
		return scanService(s.pool.QueryRow(ctx, `SELECT `+placementServiceColumns+placementServiceJoins+` WHERE n.name=$1 AND (c.slug=$2 OR c.name=$2)`, parts[0], parts[1]))
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM component_placements p JOIN components c ON c.id=p.component_id WHERE p.legacy_service_id::text=$1 OR c.slug=$1 OR c.name=$1`, selector).Scan(&count); err != nil || count != 1 {
		return domain.Service{}, ErrNotFound
	}
	return scanService(s.pool.QueryRow(ctx, `SELECT `+placementServiceColumns+placementServiceJoins+` WHERE p.legacy_service_id::text=$1 OR c.slug=$1 OR c.name=$1`, selector))
}

func (s *Postgres) CreateCLIToken(ctx context.Context, name, tokenHash, userID string, expires time.Time, checkedHash ...string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `INSERT INTO cli_tokens(name,token_hash,user_id,expires_at) SELECT $1,$2,u.id,$4 FROM users u WHERE u.id=$3 AND u.status='active' AND ($5::text[] IS NULL OR u.password_hash=ANY($5)) FOR SHARE OF u RETURNING id::text`, name, tokenHash, userID, expires, checkedHash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidCredentials
	}
	return id, err
}

func (s *Postgres) AuthenticateCLIToken(ctx context.Context, tokenHash string) (domain.CLIToken, error) {
	var token domain.CLIToken
	err := s.pool.QueryRow(ctx, `UPDATE cli_tokens t SET last_used_at=now() FROM users u LEFT JOIN LATERAL noderivo_user_workspace(u.id,NULL) w ON true
		WHERE t.user_id=u.id AND u.status='active' AND t.token_hash=$1 AND t.revoked_at IS NULL AND t.expires_at>now()
		RETURNING t.id::text,t.name,t.expires_at,u.id::text,u.username,u.role,u.status,coalesce(w.id::text,''),CASE WHEN w.owner_user_id=u.id THEN 'owner' WHEN w.id IS NOT NULL THEN 'member' ELSE '' END,u.created_at,u.updated_at`, tokenHash).Scan(
		&token.ID, &token.Name, &token.ExpiresAt, &token.User.ID, &token.User.Username, &token.User.Role, &token.User.Status, &token.User.WorkspaceID, &token.User.WorkspaceRole, &token.User.CreatedAt, &token.User.UpdatedAt)
	return token, notFound(err)
}

func (s *Postgres) RevokeCLIToken(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE cli_tokens SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) CreateTunnelAudit(ctx context.Context, tokenID, _ string, in domain.TunnelAuditInput) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `INSERT INTO tunnel_audits(service_id,node_id,cli_token_id,user_name,transport_type,local_host,local_port,target_host,target_port,client_version,status,resource_id,resource_name,resource_slug,resource_action,user_id,workspace_id,placement_id)
		SELECT p.legacy_service_id,p.node_id,t.id,u.username,$3,$4,$5,$6,$7,$8,'CREATED',r.id,r.name,r.slug,p.target_type,u.id,w.id,p.id
		FROM component_placements p JOIN components r ON r.id=p.component_id AND r.managed_at IS NOT NULL AND r.archived_at IS NULL
		JOIN cli_tokens t ON t.id=$2 AND t.revoked_at IS NULL AND t.expires_at>now()
		JOIN users u ON u.id=t.user_id AND u.status='active'
		JOIN workspaces w ON w.id=r.workspace_id AND (w.owner_user_id=u.id OR EXISTS
			(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=w.id AND m.user_id=u.id))
		JOIN nodes n ON n.id=p.node_id AND n.workspace_id=w.id
		JOIN component_capabilities cc ON cc.component_id=r.id AND cc.type=p.target_type AND cc.status<>'UNAVAILABLE'
		WHERE p.legacy_service_id=$1 AND p.status IN ('RUNNING','UNKNOWN') RETURNING id::text`, in.ServiceID, tokenID, in.Transport, in.LocalHost, in.LocalPort, in.TargetHost, in.TargetPort, in.ClientVersion).Scan(&id)
	return id, notFound(err)
}

func (s *Postgres) UpdateTunnelAudit(ctx context.Context, id, tokenID, status string, result *string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE tunnel_audits SET status=$3,result=$4,error_code=CASE WHEN $3 IN ('FAILED','LOST') THEN $4 ELSE NULL END,active_at=CASE WHEN $3='ACTIVE' THEN coalesce(active_at,now()) ELSE active_at END,ended_at=CASE WHEN $3 IN ('CLOSED','FAILED','LOST') THEN now() ELSE ended_at END,updated_at=now()
		WHERE id=$1 AND cli_token_id=$2 AND (($3='CONNECTING' AND status='CREATED') OR ($3='ACTIVE' AND status='CONNECTING') OR ($3='FAILED' AND status='CONNECTING') OR ($3 IN ('CLOSED','LOST') AND status='ACTIVE'))`, id, tokenID, status, result)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) FinalizeRelayTunnelAudit(ctx context.Context, id, status, reason, sessionID string, bytesUp, bytesDown int64) error {
	result := reason
	if status == "EXPIRED" {
		status = "FAILED"
		result = "ticket_expired"
	}
	if status != "CLOSED" && status != "FAILED" {
		status = "LOST"
	}
	tag, err := s.pool.Exec(ctx, `UPDATE tunnel_audits SET status=$2,result=$3,error_code=CASE WHEN $2 IN ('FAILED','LOST') THEN $3 ELSE NULL END,tunnel_session_id=$4,bytes_up=$5,bytes_down=$6,close_reason=$3,ended_at=now(),updated_at=now() WHERE id=$1`, id, status, result, sessionID, bytesUp, bytesDown)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Postgres) ActivateRelayTunnelAudit(ctx context.Context, id, tokenID, sessionID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE tunnel_audits SET status='ACTIVE',tunnel_session_id=$3,active_at=coalesce(active_at,now()),updated_at=now() WHERE id=$1 AND cli_token_id=$2 AND status='CONNECTING'`, id, tokenID, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Postgres) ReconcileTunnelAuditsAfterRestart(ctx context.Context) (int64, error) {
	const reason = "controller_restarted"
	tag, err := s.pool.Exec(ctx, `UPDATE tunnel_audits SET status='LOST',result=$1,error_code=$1,close_reason=$1,ended_at=coalesce(ended_at,now()),updated_at=now() WHERE status IN ('CREATED','CONNECTING','ACTIVE')`, reason)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func composeStatus(total, running, unhealthy int) string {
	switch {
	case total == 0:
		return "UNKNOWN"
	case unhealthy > 0 || (running > 0 && running < total):
		return "DEGRADED"
	case running == total:
		return "RUNNING"
	case running == 0:
		return "STOPPED"
	default:
		return "UNKNOWN"
	}
}

func (s *Postgres) UpdateNode(ctx context.Context, nodeID string, in domain.NodeInput) (domain.Node, error) {
	overrides, _ := json.Marshal(in.RoleOverrides)
	return scanNode(s.pool.QueryRow(ctx, `UPDATE nodes SET name=$2,ip_address=$3,provider=$4,region=$5,ssh_host_alias=$6,environment=$7,purpose=$8,owner_name=$9,criticality=$10,protection_mode=$11,manual_roles=$12,role_overrides=$13,updated_at=now() WHERE id=$1 RETURNING `+nodeColumns, nodeID, in.Name, in.IPAddress, in.Provider, in.Region, in.SSHHostAlias, in.Environment, in.Purpose, in.Owner, in.Criticality, in.ProtectionMode, in.ManualRoles, overrides))
}

func (s *Postgres) DeleteNode(ctx context.Context, nodeID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM nodes WHERE id=$1 FOR UPDATE`, nodeID).Scan(&id); err != nil {
		return notFound(err)
	}
	// A Placement cannot outlive its Node. Its delete trigger also revokes any
	// confirmed HTTP Profile before the Node and Agent Token are removed.
	rows, err := tx.Query(ctx, `DELETE FROM component_placements WHERE node_id=$1 RETURNING component_id::text`, nodeID)
	if err != nil {
		return err
	}
	resourceIDs := make(map[string]struct{})
	for rows.Next() {
		var resourceID string
		if err := rows.Scan(&resourceID); err != nil {
			rows.Close()
			return err
		}
		resourceIDs[resourceID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for resourceID := range resourceIDs {
		if _, err := tx.Exec(ctx, `UPDATE components SET managed_at=NULL,archived_at=coalesce(archived_at,now()),status='STOPPED',updated_at=now()
			WHERE id=$1 AND NOT EXISTS (SELECT 1 FROM component_placements WHERE component_id=$1)`, resourceID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM nodes WHERE id=$1`, nodeID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) ReplaceNodeToken(ctx context.Context, nodeID, tokenHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1)`, nodeID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `UPDATE node_tokens SET revoked_at=now() WHERE node_id=$1 AND revoked_at IS NULL`, nodeID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_tokens(node_id,token_hash) VALUES($1,$2)`, nodeID, tokenHash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) RevokeNodeToken(ctx context.Context, nodeID string) error {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1)`, nodeID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `UPDATE node_tokens SET revoked_at=now() WHERE node_id=$1 AND revoked_at IS NULL`, nodeID)
	return err
}

func (s *Postgres) AuthenticateNodeToken(ctx context.Context, tokenHash string) (string, error) {
	var nodeID string
	err := s.pool.QueryRow(ctx, `SELECT node_id::text FROM node_tokens WHERE token_hash=$1 AND revoked_at IS NULL`, tokenHash).Scan(&nodeID)
	return nodeID, notFound(err)
}

func (s *Postgres) TouchNode(ctx context.Context, nodeID, agentVersion string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	superseded, err := supersededFailedUpgrade(ctx, tx, nodeID, agentVersion)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `WITH touched AS (UPDATE nodes SET last_seen_at=now(),agent_version=$2,
		desired_agent_version=CASE WHEN $3 THEN NULL ELSE desired_agent_version END,
		agent_upgrade_status=CASE WHEN $3 THEN NULL WHEN desired_agent_version=$2 AND agent_upgrade_status IS NOT NULL THEN 'SUCCEEDED' ELSE agent_upgrade_status END,
		agent_upgrade_error=CASE WHEN $3 OR desired_agent_version=$2 THEN NULL ELSE agent_upgrade_error END,
		agent_upgrade_requested_at=CASE WHEN $3 THEN NULL ELSE agent_upgrade_requested_at END,
		agent_upgrade_completed_at=CASE WHEN $3 THEN NULL WHEN desired_agent_version=$2 AND agent_upgrade_status IS NOT NULL THEN coalesce(agent_upgrade_completed_at,now()) ELSE agent_upgrade_completed_at END
		WHERE id=$1 RETURNING id,desired_agent_version)
		UPDATE agent_upgrade_audits a SET status='SUCCEEDED',error_code=NULL,completed_at=coalesce(completed_at,now()),updated_at=now()
		FROM touched n WHERE a.node_id=n.id AND n.desired_agent_version=$2 AND a.target_version=$2 AND a.status NOT IN ('SUCCEEDED','FAILED')`, nodeID, agentVersion, superseded); err != nil {
		return err
	}
	if err := ensureBuiltinSSHService(ctx, tx, nodeID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) ApplyInventory(ctx context.Context, nodeID, agentVersion string, inventory protocol.Inventory, observedAt time.Time) error {
	interfaces, err := json.Marshal(inventory.Interfaces)
	if err != nil {
		return fmt.Errorf("encode network interfaces: %w", err)
	}
	var primary any
	if inventory.PrimaryLocalAddress != nil {
		primary = inventory.PrimaryLocalAddress.Address
	}
	tag, err := s.pool.Exec(ctx, `UPDATE nodes SET
		machine_id=coalesce(nullif($3,''),machine_id),hostname=$4,os=$5,os_version=nullif($6,''),architecture=$7,cpu_cores=$8,memory_total=$9,agent_version=$2,
		network_changed_at=CASE WHEN network_interfaces IS DISTINCT FROM $10::jsonb THEN $12 ELSE network_changed_at END,
		primary_local_changed_at=CASE WHEN host(primary_local_address) IS DISTINCT FROM $11::text THEN $12 ELSE primary_local_changed_at END,
		network_interfaces=$10::jsonb,primary_local_address=$11::inet,network_observed_at=$12,updated_at=now()
		WHERE id=$1`, nodeID, agentVersion, inventory.MachineID, inventory.Hostname, inventory.OS, inventory.OSVersion, inventory.Architecture, inventory.CPUCores, inventory.MemoryTotal, interfaces, primary, observedAt)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) ObserveNodeSource(ctx context.Context, nodeID, address string, observedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE nodes SET
		source_changed_at=CASE WHEN host(observed_source_address) IS DISTINCT FROM $2::text THEN $3 ELSE source_changed_at END,
		observed_source_address=$2::inet,source_observed_at=$3
		WHERE id=$1`, nodeID, address, observedAt)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) RequestAgentUpgrade(ctx context.Context, nodeID, targetVersion string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var fromVersion *string
	if err := tx.QueryRow(ctx, `UPDATE nodes SET desired_agent_version=$2,agent_upgrade_status='REQUESTED',agent_upgrade_error=NULL,agent_upgrade_requested_at=now(),agent_upgrade_completed_at=NULL,updated_at=now() WHERE id=$1 RETURNING agent_version`, nodeID, targetVersion).Scan(&fromVersion); err != nil {
		return notFound(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO agent_upgrade_audits(node_id,from_version,target_version,status) VALUES($1,$2,$3,'REQUESTED')`, nodeID, fromVersion, targetVersion); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) UpdateAgentUpgrade(ctx context.Context, nodeID, targetVersion, status, errorCode string) error {
	var nullableCode any
	if errorCode != "" {
		nullableCode = errorCode
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE nodes SET agent_version=CASE WHEN $3='SUCCEEDED' THEN $2 ELSE agent_version END,
		agent_upgrade_status=$3,agent_upgrade_error=$4,
		agent_upgrade_completed_at=CASE WHEN $3 IN ('SUCCEEDED','FAILED') THEN now() ELSE agent_upgrade_completed_at END,
		updated_at=now() WHERE id=$1 AND desired_agent_version=$2`, nodeID, targetVersion, status, nullableCode)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE agent_upgrade_audits SET status=$3,error_code=$4,completed_at=CASE WHEN $3 IN ('SUCCEEDED','FAILED') THEN now() ELSE completed_at END,updated_at=now()
		WHERE id=(SELECT id FROM agent_upgrade_audits WHERE node_id=$1 AND target_version=$2 ORDER BY requested_at DESC LIMIT 1)`, nodeID, targetVersion, status, nullableCode); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) ApplyReport(ctx context.Context, nodeID string, report protocol.Report) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, nodeID); err != nil {
		return false, err
	}
	superseded, err := supersededFailedUpgrade(ctx, tx, nodeID, report.AgentVersion)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE nodes SET last_seen_at=now(),agent_version=$2,
		desired_agent_version=CASE WHEN $3 THEN NULL ELSE desired_agent_version END,
		agent_upgrade_status=CASE WHEN $3 THEN NULL WHEN desired_agent_version=$2 AND agent_upgrade_status IS NOT NULL THEN 'SUCCEEDED' ELSE agent_upgrade_status END,
		agent_upgrade_error=CASE WHEN $3 OR desired_agent_version=$2 THEN NULL ELSE agent_upgrade_error END,
		agent_upgrade_requested_at=CASE WHEN $3 THEN NULL ELSE agent_upgrade_requested_at END,
		agent_upgrade_completed_at=CASE WHEN $3 THEN NULL WHEN desired_agent_version=$2 AND agent_upgrade_status IS NOT NULL THEN coalesce(agent_upgrade_completed_at,now()) ELSE agent_upgrade_completed_at END
		WHERE id=$1`, nodeID, report.AgentVersion, superseded); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE agent_upgrade_audits SET status='SUCCEEDED',error_code=NULL,completed_at=coalesce(completed_at,now()),updated_at=now()
		WHERE node_id=$1 AND target_version=$2 AND status NOT IN ('SUCCEEDED','FAILED')`, nodeID, report.AgentVersion); err != nil {
		return false, err
	}
	if err := ensureBuiltinSSHService(ctx, tx, nodeID); err != nil {
		return false, err
	}
	var lastSampled *time.Time
	var lastID *string
	err = tx.QueryRow(ctx, `SELECT last_sampled_at,last_report_id FROM node_report_state WHERE node_id=$1 FOR UPDATE`, nodeID).Scan(&lastSampled, &lastID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if lastID != nil && (*lastID == report.ReportID || !report.SampledAt.After(*lastSampled)) {
		return false, tx.Commit(ctx)
	}
	if report.System.Success && report.System.Data != nil {
		d := report.System.Data
		_, err = tx.Exec(ctx, `UPDATE nodes SET hostname=$2,os=$3,os_version=nullif($4,''),architecture=$5,cpu_cores=$6,memory_total=$7,system_last_success_at=now(),system_error_code=NULL,last_seen_at=now(),updated_at=now() WHERE id=$1`, nodeID, d.Hostname, d.OS, d.OSVersion, d.Architecture, d.CPUCores, d.MemoryTotal)
	} else {
		_, err = tx.Exec(ctx, `UPDATE nodes SET system_error_code=$2,last_seen_at=now() WHERE id=$1`, nodeID, nullableError(report.System.ErrorCode))
	}
	if err != nil {
		return false, err
	}
	if report.Metrics.Success && report.Metrics.Data != nil {
		d := report.Metrics.Data
		disks, marshalErr := json.Marshal(d.Disks)
		if marshalErr != nil {
			return false, marshalErr
		}
		_, err = tx.Exec(ctx, `INSERT INTO node_metrics(node_id,cpu_usage_percent,memory_total,memory_available,memory_used,memory_usage_percent,disks,load_1,load_5,load_15,uptime_seconds,sampled_at,received_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now()) ON CONFLICT(node_id) DO UPDATE SET cpu_usage_percent=excluded.cpu_usage_percent,memory_total=excluded.memory_total,memory_available=excluded.memory_available,memory_used=excluded.memory_used,memory_usage_percent=excluded.memory_usage_percent,disks=excluded.disks,load_1=excluded.load_1,load_5=excluded.load_5,load_15=excluded.load_15,uptime_seconds=excluded.uptime_seconds,sampled_at=excluded.sampled_at,received_at=now()`, nodeID, d.CPUUsagePercent, d.MemoryTotal, d.MemoryAvailable, d.MemoryUsed, d.MemoryUsagePercent, disks, d.Load1, d.Load5, d.Load15, d.UptimeSeconds, report.SampledAt)
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE nodes SET metrics_last_success_at=now(),metrics_error_code=NULL WHERE id=$1`, nodeID)
		}
	} else {
		_, err = tx.Exec(ctx, `UPDATE nodes SET metrics_error_code=$2 WHERE id=$1`, nodeID, nullableError(report.Metrics.ErrorCode))
	}
	if err != nil {
		return false, err
	}
	if report.Docker.Success && report.Docker.Data != nil {
		if err = applyDockerSnapshot(ctx, tx, nodeID, report.Docker); err == nil {
			err = reconcileDockerEndpoints(ctx, tx, nodeID, report.Docker)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE nodes SET docker_last_success_at=now(),docker_last_attempt_at=now(),docker_error_code=NULL WHERE id=$1`, nodeID)
		}
	} else {
		_, err = tx.Exec(ctx, `UPDATE nodes SET docker_last_attempt_at=now(),docker_error_code=$2 WHERE id=$1`, nodeID, nullableError(report.Docker.ErrorCode))
	}
	if err != nil {
		return false, err
	}
	if report.Services.Success && report.Services.Data != nil {
		if err := applySystemServices(ctx, tx, nodeID, report.Services); err != nil {
			return false, err
		}
		if err := reconcileHostEndpoints(ctx, tx, nodeID, report.Services.Data); err != nil {
			return false, err
		}
	}
	if len(report.Ingress.Sources) > 0 || report.Ingress.Success && report.Ingress.Data != nil {
		if err := applyIngressRoutes(ctx, tx, nodeID, report.Ingress); err != nil {
			return false, err
		}
	}
	if report.Docker.Success && report.Docker.Complete && report.Docker.Data != nil {
		ids := make([]string, 0, len(report.Docker.Data.Containers))
		for _, container := range report.Docker.Data.Containers {
			ids = append(ids, container.ContainerID)
		}
		if _, err := tx.Exec(ctx, `UPDATE node_ingress_routes SET removed_at=now() WHERE node_id=$1 AND source_instance<>'host' AND removed_at IS NULL AND NOT (source_instance=ANY($2::text[]))`, nodeID, ids); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE node_ingress_sources SET removed_at=now() WHERE node_id=$1 AND instance<>'host' AND removed_at IS NULL AND NOT (instance=ANY($2::text[]))`, nodeID, ids); err != nil {
			return false, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO node_report_state(node_id,last_report_id,last_sampled_at) VALUES($1,$2,$3) ON CONFLICT(node_id) DO UPDATE SET last_report_id=excluded.last_report_id,last_sampled_at=excluded.last_sampled_at,updated_at=now()`, nodeID, report.ReportID, report.SampledAt)
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func ensureBuiltinSSHService(ctx context.Context, tx pgx.Tx, nodeID string) error {
	var resourceID string
	err := tx.QueryRow(ctx, `SELECT component_id::text FROM component_placements
		WHERE node_id=$1 AND discovery_key='builtin:ssh' FOR UPDATE`, nodeID).Scan(&resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `WITH new_id AS (SELECT gen_random_uuid() AS id)
			INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at)
			SELECT new_id.id,'ssh-'||replace(n.id::text,'-',''),'SSH','ssh','UNKNOWN','builtin',new_id.id,n.workspace_id,now()
			FROM new_id,nodes n WHERE n.id=$1 RETURNING id::text`, nodeID).Scan(&resourceID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO component_placements
			(component_id,node_id,runtime_type,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type,discovery_key)
			VALUES($1,$2,'systemd','host','127.0.0.1',22,'UNKNOWN','builtin',$1,'ssh','builtin:ssh')`, resourceID, nodeID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id)
			VALUES($1,'ssh','AVAILABLE',$1)`, resourceID)
		return err
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE component_placements SET status='UNKNOWN',runtime_type='systemd',runtime_ref=NULL,
		endpoint_type='host',endpoint_host='127.0.0.1',endpoint_port=22,target_type='ssh',source='builtin',discovery_key='builtin:ssh',updated_at=now()
		WHERE component_id=$1 AND node_id=$2 AND discovery_key='builtin:ssh'`, resourceID, nodeID)
	return err
}

func applyIngressRoutes(ctx context.Context, tx pgx.Tx, nodeID string, module protocol.IngressModule) error {
	// Legacy mixed Caddy/HAProxy reports have no per-source completeness.
	// Preserve their observations without treating either source as a complete
	// inventory; otherwise a failed collector could erase a healthy source.
	if len(module.Sources) == 0 {
		if module.Data == nil {
			return nil
		}
		return upsertIngressRoutes(ctx, tx, nodeID, "host", module.Data.Routes)
	}
	for _, source := range module.Sources {
		if source.Source == "" || source.Instance == "" {
			continue
		}
		switch source.Status {
		case "complete", "partial", "failed", "unsupported":
		default:
			continue
		}
		_, err := tx.Exec(ctx, `INSERT INTO node_ingress_sources(node_id,source,instance,status,error_code,last_complete_at)
			VALUES($1,$2,$3,$4,$5,CASE WHEN $4='complete' THEN now() ELSE NULL END)
			ON CONFLICT(node_id,source,instance) DO UPDATE SET status=excluded.status,error_code=excluded.error_code,
			last_attempt_at=now(),last_complete_at=CASE WHEN excluded.status='complete' THEN now() ELSE node_ingress_sources.last_complete_at END,removed_at=NULL`,
			nodeID, source.Source, source.Instance, source.Status, source.ErrorCode)
		if err != nil {
			return err
		}
		if source.Status != "complete" && source.Status != "partial" {
			continue
		}
		validRoutes := make([]protocol.IngressRoute, 0, len(source.Routes))
		for _, route := range source.Routes {
			if route.Source == source.Source && (route.Instance == "" || route.Instance == source.Instance) {
				validRoutes = append(validRoutes, route)
			}
		}
		if err := upsertIngressRoutes(ctx, tx, nodeID, source.Instance, validRoutes); err != nil {
			return err
		}
		if source.Status == "complete" {
			seen := make([]string, 0, len(validRoutes))
			for _, route := range validRoutes {
				seen = append(seen, route.Key)
			}
			if _, err := tx.Exec(ctx, `UPDATE node_ingress_routes SET removed_at=now()
				WHERE node_id=$1 AND source=$2 AND source_instance=$3 AND removed_at IS NULL
				AND NOT (route_key=ANY($4::text[]))`, nodeID, source.Source, source.Instance, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func upsertIngressRoutes(ctx context.Context, tx pgx.Tx, nodeID, instance string, routes []protocol.IngressRoute) error {
	for _, route := range routes {
		if route.Key == "" || route.Source == "" || len(route.Domains) == 0 {
			continue
		}
		domains, err := json.Marshal(route.Domains)
		if err != nil {
			return err
		}
		listeners, err := json.Marshal(route.Listeners)
		if err != nil {
			return err
		}
		upstreams, err := json.Marshal(route.Upstreams)
		if err != nil {
			return err
		}
		redirects, err := json.Marshal(route.Redirects)
		if err != nil {
			return err
		}
		probe := route.TLS
		if probe == nil {
			probe = &protocol.TLSProbeResult{Status: "unknown"}
		}
		var checkedAt any
		if !probe.CheckedAt.IsZero() {
			checkedAt = probe.CheckedAt
		}
		if _, err := tx.Exec(ctx, `INSERT INTO node_ingress_routes(node_id,source,route_key,domains,listeners,upstreams,redirects,source_instance,route_id,hostname,entrypoint,tls_enabled,tls_status,tls_error_code,tls_checked_at,tls_expires_at,tls_days_remaining,tls_connect_address,tls_network_view)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
			ON CONFLICT(node_id,source,route_key) DO UPDATE SET domains=excluded.domains,listeners=excluded.listeners,upstreams=excluded.upstreams,redirects=excluded.redirects,source_instance=excluded.source_instance,route_id=excluded.route_id,hostname=excluded.hostname,entrypoint=excluded.entrypoint,tls_enabled=excluded.tls_enabled,tls_status=excluded.tls_status,tls_error_code=excluded.tls_error_code,tls_checked_at=excluded.tls_checked_at,tls_expires_at=excluded.tls_expires_at,tls_days_remaining=excluded.tls_days_remaining,tls_connect_address=excluded.tls_connect_address,tls_network_view=excluded.tls_network_view,last_seen_at=now(),removed_at=NULL`,
			nodeID, route.Source, route.Key, domains, listeners, upstreams, redirects, instance, route.RouteID, route.Hostname, route.EntryPoint, route.TLSEnabled, probe.Status, probe.ErrorCode, checkedAt, probe.ExpiresAt, probe.DaysRemaining, probe.ConnectAddress, probe.NetworkView); err != nil {
			return err
		}
	}
	return nil
}

func applySystemServices(ctx context.Context, tx pgx.Tx, nodeID string, module protocol.ServicesModule) error {
	seen := make([]string, 0, len(module.Data.Items))
	for _, service := range module.Data.Items {
		seen = append(seen, service.Name)
		if _, err := tx.Exec(ctx, `INSERT INTO node_system_services(node_id,name,state) VALUES($1,$2,$3)
			ON CONFLICT(node_id,name) DO UPDATE SET state=excluded.state,last_seen_at=now(),removed_at=NULL`, nodeID, service.Name, service.State); err != nil {
			return err
		}
	}
	if module.Complete {
		_, err := tx.Exec(ctx, `UPDATE node_system_services SET removed_at=now() WHERE node_id=$1 AND removed_at IS NULL AND NOT (name=ANY($2::text[]))`, nodeID, seen)
		return err
	}
	return nil
}

type discoveredService struct {
	Key          string
	Name         string
	Version      string
	Status       string
	RuntimeRef   string
	EndpointType string
	EndpointHost string
	EndpointPort int
	InternalHost string
	InternalPort int
}

func discoverPostgres(container protocol.Container) (discoveredService, bool) {
	typeOverride := strings.ToLower(strings.TrimSpace(container.NoderivoType))
	if typeOverride != "" && typeOverride != "postgres" {
		return discoveredService{}, false
	}
	imageMatch, version := postgresImage(container.Image)
	portMatch := false
	endpointType, endpointHost, endpointPort := "docker", container.Name, 5432
	for _, port := range container.Ports {
		if port.Protocol != "tcp" || port.ContainerPort != 5432 {
			continue
		}
		portMatch = true
		if port.HostPort > 0 {
			ip := net.ParseIP(port.HostIP)
			if ip != nil && ip.IsLoopback() {
				endpointType, endpointHost, endpointPort = "host", port.HostIP, port.HostPort
			}
		}
	}
	if typeOverride != "postgres" && !imageMatch && !portMatch {
		return discoveredService{}, false
	}
	name := strings.TrimSpace(container.NoderivoName)
	if name == "" {
		name = strings.TrimSpace(container.ComposeService)
	}
	if name == "" {
		name = strings.TrimSpace(container.Name)
	}
	if name == "" {
		name = "postgres"
	}
	if len(name) > 100 {
		name = name[:92] + "-" + container.ContainerID[:7]
	}
	key := "container:" + container.Name
	if container.ComposeProject != "" && container.ComposeService != "" {
		key = "compose:" + container.ComposeProject + ":" + container.ComposeService
	}
	status := "STOPPED"
	if strings.EqualFold(container.State, "running") {
		status = "RUNNING"
		if strings.EqualFold(container.HealthStatus, "unhealthy") {
			status = "DEGRADED"
		}
	}
	return discoveredService{Key: key, Name: name, Version: version, Status: status, RuntimeRef: container.ContainerID, EndpointType: endpointType, EndpointHost: endpointHost, EndpointPort: endpointPort, InternalHost: container.Name, InternalPort: 5432}, true
}

func postgresImage(image string) (bool, string) {
	base := image
	if slash := strings.LastIndex(base, "/"); slash >= 0 {
		base = base[slash+1:]
	}
	base = strings.SplitN(base, "@", 2)[0]
	name, version, _ := strings.Cut(base, ":")
	version = strings.SplitN(version, "-", 2)[0]
	return name == "postgres" || name == "postgresql", version
}

func reconcileDockerServices(ctx context.Context, tx pgx.Tx, nodeID string, module protocol.DockerModule) error {
	seen := make([]string, 0)
	for _, container := range module.Data.Containers {
		service, ok := discoverPostgres(container)
		if !ok {
			continue
		}
		seen = append(seen, service.Key)
		if _, err := tx.Exec(ctx, `INSERT INTO service_candidates(node_id,discovery_key,suggested_name,type,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,internal_host,internal_port,status,state)
			VALUES($1,$2,$3,'postgres','docker',$4,$5,$6,$7,$8,$9,$10,'PENDING')
			ON CONFLICT(node_id,discovery_key) DO UPDATE SET suggested_name=excluded.suggested_name,runtime_ref=excluded.runtime_ref,endpoint_type=excluded.endpoint_type,endpoint_host=excluded.endpoint_host,endpoint_port=excluded.endpoint_port,internal_host=excluded.internal_host,internal_port=excluded.internal_port,status=excluded.status,last_seen_at=now()`, nodeID, service.Key, service.Name, service.RuntimeRef, service.EndpointType, service.EndpointHost, service.EndpointPort, service.InternalHost, service.InternalPort, service.Status); err != nil {
			return err
		}
	}
	if !module.Complete {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE service_candidates SET status='STOPPED',last_seen_at=now() WHERE node_id=$1 AND NOT (discovery_key=ANY($2::text[])) AND status<>'STOPPED'`, nodeID, seen)
	return err
}

func applyDockerSnapshot(ctx context.Context, tx pgx.Tx, nodeID string, module protocol.DockerModule) error {
	projects := make(map[string]string)
	projectDirs := make(map[string]string)
	for _, c := range module.Data.Containers {
		if c.ComposeProject != "" {
			if _, ok := projectDirs[c.ComposeProject]; !ok || projectDirs[c.ComposeProject] == "" {
				projectDirs[c.ComposeProject] = c.ComposeWorkingDir
			}
		}
	}
	for name, directory := range projectDirs {
		var workloadID string
		if err := tx.QueryRow(ctx, `INSERT INTO workloads(node_id,kind,external_id,name,first_seen_at,last_seen_at) VALUES($1,'docker_compose_project',$2,$2,now(),now()) ON CONFLICT(node_id,kind,external_id) DO UPDATE SET name=excluded.name,last_seen_at=now(),removed_at=NULL,updated_at=now() RETURNING id::text`, nodeID, name).Scan(&workloadID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO compose_projects(workload_id,name,working_directory) VALUES($1,$2,NULLIF($3,'')) ON CONFLICT(workload_id) DO UPDATE SET name=excluded.name,working_directory=excluded.working_directory`, workloadID, name, directory); err != nil {
			return err
		}
		projects[name] = workloadID
	}
	containerIDs := make([]string, 0, len(module.Data.Containers))
	for _, c := range module.Data.Containers {
		containerIDs = append(containerIDs, c.ContainerID)
		var workloadID string
		if err := tx.QueryRow(ctx, `INSERT INTO workloads(node_id,kind,external_id,name,first_seen_at,last_seen_at) VALUES($1,'docker_container',$2,$3,now(),now()) ON CONFLICT(node_id,kind,external_id) DO UPDATE SET name=excluded.name,last_seen_at=now(),removed_at=NULL,updated_at=now() RETURNING id::text`, nodeID, c.ContainerID, c.Name).Scan(&workloadID); err != nil {
			return err
		}
		ports, err := json.Marshal(c.Ports)
		if err != nil {
			return err
		}
		var projectID any
		if value := projects[c.ComposeProject]; value != "" {
			projectID = value
		}
		_, err = tx.Exec(ctx, `INSERT INTO containers(workload_id,container_id,image,state,status,health_status,container_created_at,started_at,finished_at,restart_count,exit_code,ports,compose_project_id,compose_service,compose_oneoff,details_collected_at,swarm_service_id,swarm_task_id,restart_policy)
			VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,$9,$10,$11,$12,$13,NULLIF($14,''),$15,CASE WHEN $16 THEN now() ELSE NULL END,NULLIF($17,''),NULLIF($18,''),CASE WHEN $16 THEN NULLIF($19,'') ELSE NULL END)
			ON CONFLICT(workload_id) DO UPDATE SET container_id=excluded.container_id,image=excluded.image,state=excluded.state,status=excluded.status,container_created_at=excluded.container_created_at,ports=excluded.ports,compose_project_id=excluded.compose_project_id,compose_service=excluded.compose_service,compose_oneoff=excluded.compose_oneoff,
			health_status=CASE WHEN $16 THEN excluded.health_status ELSE containers.health_status END,started_at=CASE WHEN $16 THEN excluded.started_at ELSE containers.started_at END,finished_at=CASE WHEN $16 THEN excluded.finished_at ELSE containers.finished_at END,restart_count=CASE WHEN $16 THEN excluded.restart_count ELSE containers.restart_count END,exit_code=CASE WHEN $16 THEN excluded.exit_code ELSE containers.exit_code END,details_collected_at=CASE WHEN $16 THEN now() ELSE containers.details_collected_at END,swarm_service_id=excluded.swarm_service_id,swarm_task_id=excluded.swarm_task_id,restart_policy=CASE WHEN $16 THEN excluded.restart_policy ELSE containers.restart_policy END`, workloadID, c.ContainerID, c.Image, c.State, c.Status, c.HealthStatus, c.CreatedAt, c.StartedAt, c.FinishedAt, c.RestartCount, c.ExitCode, ports, projectID, c.ComposeService, c.ComposeOneoff, c.DetailsComplete, c.SwarmServiceID, c.SwarmTaskID, c.RestartPolicy)
		if err != nil {
			return err
		}
	}
	if !module.Complete {
		return nil
	}
	if module.Data.SwarmComplete {
		ids := make([]string, 0, len(module.Data.SwarmServices))
		for _, service := range module.Data.SwarmServices {
			ids = append(ids, service.ID)
			if _, err := tx.Exec(ctx, `INSERT INTO swarm_services(node_id,service_id,name,desired,running,last_seen_at) VALUES($1,$2,$3,$4,$5,now()) ON CONFLICT(node_id,service_id) DO UPDATE SET name=excluded.name,desired=excluded.desired,running=excluded.running,last_seen_at=now(),removed_at=NULL`, nodeID, service.ID, service.Name, service.Desired, service.Running); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE swarm_services SET removed_at=now() WHERE node_id=$1 AND removed_at IS NULL AND NOT (service_id=ANY($2::text[]))`, nodeID, ids); err != nil {
			return err
		}
	}
	projectNames := make([]string, 0, len(projects))
	for name := range projects {
		projectNames = append(projectNames, name)
	}
	if _, err := tx.Exec(ctx, `UPDATE workloads SET removed_at=now(),updated_at=now() WHERE node_id=$1 AND kind='docker_container' AND removed_at IS NULL AND NOT (external_id=ANY($2::text[]))`, nodeID, containerIDs); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE workloads SET removed_at=now(),updated_at=now() WHERE node_id=$1 AND kind='docker_compose_project' AND removed_at IS NULL AND NOT (external_id=ANY($2::text[]))`, nodeID, projectNames)
	return err
}

func nullableError(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	return nil
}

func (s *Postgres) SetGatewayCapability(ctx context.Context, node string, value bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE nodes SET gateway_capable=$2 WHERE id=$1 AND gateway_capable IS DISTINCT FROM $2`, node, value)
	return err
}
