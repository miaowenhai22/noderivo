package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/miaonex/noderivo/server/internal/domain"
)

// HTTPProfile pins a user-confirmed, managed TCP Resource Placement. It is not
// inferred from a port number or a discovery hint.
type HTTPProfile struct {
	ResourceID, WorkspaceID, ServiceID, Scheme, EndpointType string
	EndpointHost                                             string
	EndpointPort                                             int
	Enabled                                                  bool
	Revision                                                 int64
	ConfirmedByUserID                                        string
	ConfirmedAt, UpdatedAt                                   time.Time
}

const httpProfileColumns = `p.resource_id::text,p.workspace_id::text,p.service_id::text,p.scheme,p.confirmed_endpoint_type,coalesce(p.confirmed_host,''),p.confirmed_port,p.enabled,p.revision,p.confirmed_by_user_id::text,p.confirmed_at,p.updated_at`

func scanHTTPProfile(row pgx.Row) (HTTPProfile, error) {
	var p HTTPProfile
	err := row.Scan(&p.ResourceID, &p.WorkspaceID, &p.ServiceID, &p.Scheme, &p.EndpointType,
		&p.EndpointHost, &p.EndpointPort, &p.Enabled, &p.Revision, &p.ConfirmedByUserID, &p.ConfirmedAt, &p.UpdatedAt)
	return p, notFound(err)
}

// ListHTTPProfiles returns only profiles visible through the caller's workspace
// scope. This powers the Console state without exposing endpoint coordinates.
func (s *Postgres) ListHTTPProfiles(ctx context.Context) ([]HTTPProfile, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+httpProfileColumns+` FROM resource_http_profiles p
		JOIN components c ON c.id=p.resource_id AND c.workspace_id=p.workspace_id AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type='tcp' AND cc.status<>'UNAVAILABLE'
		JOIN component_placements cp ON cp.id=p.placement_id AND cp.component_id=c.id AND cp.legacy_service_id=p.service_id
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=p.workspace_id
		WHERE p.enabled AND p.scheme='http' AND cp.target_type='tcp' AND cp.source='discovery'
			AND (cp.runtime_type='docker' OR (cp.runtime_type='systemd' AND cp.runtime_ref ~ '^socket:[0-9]+$' AND cp.endpoint_type='host' AND cp.endpoint_host IN ('127.0.0.1','::1')))
			AND cp.status IN ('RUNNING','UNKNOWN')
			AND cp.endpoint_type=p.confirmed_endpoint_type AND cp.endpoint_port=p.confirmed_port
			AND (cp.endpoint_type<>'host' OR cp.endpoint_host=p.confirmed_host)
		ORDER BY p.resource_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var profiles []HTTPProfile
	for rows.Next() {
		p, err := scanHTTPProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	return profiles, rows.Err()
}

// ConfirmHTTPProfile accepts IDs only. The endpoint and ownership facts are
// selected from the current scoped Resource/Capability/Placement rows.
func (s *Postgres) ConfirmHTTPProfile(ctx context.Context, resourceID, serviceID, userID string) (HTTPProfile, error) {
	return scanHTTPProfile(s.pool.QueryRow(ctx, `INSERT INTO resource_http_profiles AS p
		(resource_id,workspace_id,service_id,confirmed_endpoint_type,confirmed_host,confirmed_port,confirmed_by_user_id)
		SELECT c.id,c.workspace_id,cp.legacy_service_id,cp.endpoint_type,
			CASE WHEN cp.endpoint_type='host' THEN cp.endpoint_host ELSE NULL END,cp.endpoint_port,u.id
		FROM components c
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type='tcp' AND cc.status<>'UNAVAILABLE'
		JOIN component_placements cp ON cp.component_id=c.id AND cp.legacy_service_id=$2 AND cp.target_type='tcp' AND cp.source='discovery'
			AND (cp.runtime_type='docker' OR (cp.runtime_type='systemd' AND cp.runtime_ref ~ '^socket:[0-9]+$' AND cp.endpoint_type='host' AND cp.endpoint_host IN ('127.0.0.1','::1')))
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=c.workspace_id
		JOIN workspaces w ON w.id=c.workspace_id AND w.owner_user_id=$3
		JOIN users u ON u.id=w.owner_user_id AND u.status='active'
		WHERE c.id=$1 AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
			AND cp.status IN ('RUNNING','UNKNOWN')
		ON CONFLICT (resource_id) DO UPDATE SET
			service_id=EXCLUDED.service_id,confirmed_endpoint_type=EXCLUDED.confirmed_endpoint_type,
			confirmed_host=EXCLUDED.confirmed_host,confirmed_port=EXCLUDED.confirmed_port,
			enabled=true,revision=p.revision+1,confirmed_by_user_id=EXCLUDED.confirmed_by_user_id,
			confirmed_at=now(),updated_at=now()
		RETURNING `+httpProfileColumns, resourceID, serviceID, userID))
}

const approvedHTTPJoins = ` FROM resource_http_profiles p
		JOIN components c ON c.id=p.resource_id AND c.workspace_id=p.workspace_id
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type='tcp' AND cc.status<>'UNAVAILABLE'
		JOIN component_placements cp ON cp.id=p.placement_id AND cp.component_id=c.id AND cp.legacy_service_id=p.service_id
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=p.workspace_id
		JOIN workspaces w ON w.id=p.workspace_id AND w.owner_user_id=p.confirmed_by_user_id
		JOIN users u ON u.id=w.owner_user_id AND u.status='active'
		WHERE p.resource_id=$1 AND p.enabled AND p.scheme='http'
			AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
			AND cp.target_type='tcp' AND cp.source='discovery' AND cp.status IN ('RUNNING','UNKNOWN')
			AND (cp.runtime_type='docker' OR (cp.runtime_type='systemd' AND cp.runtime_ref ~ '^socket:[0-9]+$' AND cp.endpoint_type='host' AND cp.endpoint_host IN ('127.0.0.1','::1')))
			AND cp.endpoint_type=p.confirmed_endpoint_type AND cp.endpoint_port=p.confirmed_port
			AND (cp.endpoint_type <> 'host' OR cp.endpoint_host=p.confirmed_host)`

// WebAccessTarget contains only the current authorization and routing facts.
// It is used within one request and never cached across authorizations.
type WebAccessTarget struct {
	ProfileRevision int64
	Policy          AccessPolicy
	Service         domain.Service
	GatewayOrigin   string
}

// GetWebAccessTarget reads the approved placement, policy and node override
// from the same workspace-scoped snapshot. The separate session lookup still
// verifies the current login and membership before we reach this query.
func (s *Postgres) GetWebAccessTarget(ctx context.Context, resourceID string) (WebAccessTarget, error) {
	var out WebAccessTarget
	svc := &out.Service
	policy := &out.Policy
	var version string
	var capable, fresh bool
	err := s.pool.readOne(ctx, `SELECT p.revision,c.id::text,c.workspace_id::text,c.access_policy,c.access_policy_revision,
		cp.legacy_service_id::text,cp.node_id::text,cp.target_type,cp.status,cp.runtime_type,cp.runtime_ref,
		cp.endpoint_type,cp.endpoint_host,cp.endpoint_port,cp.internal_port,
		coalesce(n.agent_version,''),n.gateway_capable,coalesce(c.last_discovered_at > now()-interval '15 minutes',false),
		coalesce(nullif(n.gateway_origin,''),w.gateway_origin)`+approvedHTTPJoins, resourceID).Scan(
		&out.ProfileRevision, &policy.ResourceID, &policy.WorkspaceID, &policy.Level, &policy.Revision,
		&svc.ID, &svc.NodeID, &svc.Type, &svc.Status, &svc.RuntimeType, &svc.RuntimeRef,
		&svc.EndpointType, &svc.EndpointHost, &svc.EndpointPort, &svc.InternalPort,
		&version, &capable, &fresh, &out.GatewayOrigin)
	if err != nil {
		return WebAccessTarget{}, notFound(err)
	}
	if svc.RuntimeType == "systemd" {
		svc.Source = "host"
		if !validHostSocket(svc.Status == "RUNNING" && fresh, capable, version) {
			return WebAccessTarget{}, ErrNotFound
		}
	} else {
		svc.Source = "docker"
		if err := s.ValidateDockerTunnelTarget(ctx, *svc); err != nil {
			return WebAccessTarget{}, err
		}
	}
	return out, nil
}

// GetApprovedHTTPProfile fails closed when discovery or ownership no longer
// matches the confirmation. The caller must additionally validate live Docker
// runtime evidence and Agent availability immediately before dialing.
func (s *Postgres) GetApprovedHTTPProfile(ctx context.Context, resourceID string) (HTTPProfile, domain.Service, error) {
	p, err := scanHTTPProfile(s.pool.QueryRow(ctx, `SELECT `+httpProfileColumns+approvedHTTPJoins, resourceID))
	if err != nil {
		return HTTPProfile{}, domain.Service{}, err
	}
	service, err := s.GetService(ctx, p.ServiceID)
	if err != nil {
		return HTTPProfile{}, domain.Service{}, err
	}
	if service.Type != "tcp" || (service.Source != "docker" && service.Source != "host") || (service.RuntimeType != "docker" && service.RuntimeType != "systemd") || service.Status == "STOPPED" || service.EndpointType != p.EndpointType || service.EndpointPort != p.EndpointPort || (p.EndpointType == "host" && service.EndpointHost != p.EndpointHost) {
		return HTTPProfile{}, domain.Service{}, ErrNotFound
	}
	if err := s.ValidateDockerTunnelTarget(ctx, service); err != nil {
		return HTTPProfile{}, domain.Service{}, err
	}
	return p, service, nil
}

func (s *Postgres) DisableHTTPProfile(ctx context.Context, resourceID, userID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE resource_http_profiles p SET enabled=false,revision=p.revision+1,updated_at=now()
		FROM workspaces w WHERE p.resource_id=$1 AND p.enabled AND w.id=p.workspace_id AND w.owner_user_id=$2`, resourceID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateWebAccessAudit records one internal web Tunnel. The optional future
// browser Access Session ID is an opaque correlation value, never a credential.
func (s *Postgres) CreateWebAccessAudit(ctx context.Context, userID, resourceID, accessSessionID string) (string, error) {
	var id string
	var sessionID any
	if accessSessionID != "" {
		sessionID = accessSessionID
	}
	err := s.pool.QueryRow(ctx, `INSERT INTO web_access_audits
		(user_id,workspace_id,resource_id,resource_name,resource_slug,service_id,node_id,profile_revision,access_session_id,request_count,placement_id)
		SELECT u.id,p.workspace_id,c.id,c.name,c.slug,cp.legacy_service_id,cp.node_id,p.revision,$3,1,cp.id
		FROM resource_http_profiles p
		JOIN components c ON c.id=p.resource_id AND c.workspace_id=p.workspace_id
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type='tcp' AND cc.status<>'UNAVAILABLE'
		JOIN component_placements cp ON cp.id=p.placement_id AND cp.component_id=c.id AND cp.legacy_service_id=p.service_id
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=p.workspace_id
		JOIN users u ON u.id=$1 AND u.status='active'
		WHERE p.resource_id=$2 AND p.enabled AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
			AND (EXISTS (SELECT 1 FROM workspaces w WHERE w.id=p.workspace_id AND w.owner_user_id=u.id)
				OR EXISTS (SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=p.workspace_id AND m.user_id=u.id))
			AND cp.target_type='tcp' AND cp.source='discovery' AND cp.status IN ('RUNNING','UNKNOWN')
			AND (cp.runtime_type='docker' OR (cp.runtime_type='systemd' AND cp.runtime_ref ~ '^socket:[0-9]+$' AND cp.endpoint_type='host' AND cp.endpoint_host IN ('127.0.0.1','::1')))
			AND cp.endpoint_type=p.confirmed_endpoint_type AND cp.endpoint_port=p.confirmed_port
			AND (cp.endpoint_type <> 'host' OR cp.endpoint_host=p.confirmed_host)
		RETURNING id::text`, userID, resourceID, sessionID).Scan(&id)
	return id, notFound(err)
}

func (s *Postgres) ActivateWebAccessAudit(ctx context.Context, id, tunnelSessionID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE web_access_audits SET status='ACTIVE',tunnel_session_id=$2,
		active_at=coalesce(active_at,now()),updated_at=now() WHERE id=$1 AND status='CREATED'`, id, tunnelSessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Postgres) FinalizeWebAccessAudit(ctx context.Context, id, status, reason, tunnelSessionID string, bytesUp, bytesDown int64) error {
	if status == "EXPIRED" {
		status, reason = "FAILED", "ticket_expired"
	}
	if status != "FAILED" && status != "CLOSED" {
		status = "LOST"
	}
	if bytesUp < 0 || bytesDown < 0 {
		return errors.New("negative web audit byte count")
	}
	tag, err := s.pool.Exec(ctx, `UPDATE web_access_audits SET status=$2,result=$3,close_reason=$3,
		tunnel_session_id=$4,bytes_up=$5,bytes_down=$6,ended_at=now(),updated_at=now()
		WHERE id=$1 AND status IN ('CREATED','ACTIVE')`, id, status, reason, tunnelSessionID, bytesUp, bytesDown)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Postgres) ReconcileWebAccessAuditsAfterRestart(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE web_access_audits SET status='LOST',result='controller_restarted',
		close_reason='controller_restarted',ended_at=now(),updated_at=now() WHERE status IN ('CREATED','ACTIVE')`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
