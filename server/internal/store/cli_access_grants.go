package store

import (
	"context"
	"errors"
	"time"
)

var ErrGrantLimit = errors.New("too many pending CLI grants")

type CLIAccessGrant struct {
	ID, TokenID, UserID, WorkspaceID, ResourceID, ResourceName, ServiceID string
	PolicyLevel, SecretHash, ConsoleHash                                  string
	PolicyRevision                                                        int64
	DevicePublicKey                                                       []byte
	Approved                                                              bool
	ExpiresAt                                                             time.Time
}

type CLIAccessGrantStore interface {
	CreateCLIAccessGrant(context.Context, string, string, string, string, []byte, string) (CLIAccessGrant, error)
	GetCLIAccessGrantForBrowser(context.Context, string, string, string) (CLIAccessGrant, error)
	ApproveCLIAccessGrant(context.Context, string, string, string) (CLIAccessGrant, error)
	GetCLIAccessGrantForCLI(context.Context, string, string, string) (CLIAccessGrant, error)
	ConsumeCLIAccessGrantNonce(context.Context, string, string, string) error
	ValidateCLIAccessGrant(context.Context, string) error
	DeleteExpiredCLIAccessGrants(context.Context) error
}

const grantColumns = `g.id::text,g.cli_token_id::text,g.user_id::text,g.workspace_id::text,g.resource_id::text,c.name,g.service_id::text,g.policy_level,g.policy_revision,g.device_public_key,g.secret_hash,coalesce(g.console_session_hash,''),g.approved_at IS NOT NULL,g.expires_at`

func scanCLIAccessGrant(row interface{ Scan(...any) error }) (CLIAccessGrant, error) {
	var g CLIAccessGrant
	err := row.Scan(&g.ID, &g.TokenID, &g.UserID, &g.WorkspaceID, &g.ResourceID, &g.ResourceName, &g.ServiceID, &g.PolicyLevel, &g.PolicyRevision, &g.DevicePublicKey, &g.SecretHash, &g.ConsoleHash, &g.Approved, &g.ExpiresAt)
	return g, notFound(err)
}

func (s *Postgres) CreateCLIAccessGrant(ctx context.Context, tokenID, userID, resourceID, serviceID string, devicePublicKey []byte, secretHash string) (CLIAccessGrant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CLIAccessGrant{}, err
	}
	defer tx.Rollback(ctx)
	// Serialize pending-grant limits for this identity without locking unrelated users.
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND status='active' FOR UPDATE`, userID).Scan(&locked); err != nil {
		return CLIAccessGrant{}, notFound(err)
	}
	var pending int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM cli_access_grants WHERE user_id=$1 AND approved_at IS NULL AND revoked_at IS NULL AND expires_at>now()`, userID).Scan(&pending); err != nil {
		return CLIAccessGrant{}, err
	}
	if pending >= 5 {
		return CLIAccessGrant{}, ErrGrantLimit
	}
	var grantID string
	err = tx.QueryRow(ctx, `INSERT INTO cli_access_grants(cli_token_id,user_id,workspace_id,resource_id,service_id,placement_id,node_id,target_generation,policy_revision,policy_level,device_public_key,secret_hash,expires_at)
		SELECT t.id,u.id,c.workspace_id,c.id,cp.legacy_service_id,cp.id,cp.node_id,cp.target_generation,c.access_policy_revision,c.access_policy,$5,$6,now()+interval '2 minutes'
		FROM components c JOIN component_placements cp ON cp.component_id=c.id AND cp.legacy_service_id=$4 AND cp.status IN ('RUNNING','UNKNOWN')
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=c.workspace_id
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type=cp.target_type AND cc.status<>'UNAVAILABLE'
		JOIN cli_tokens t ON t.id=$1 AND t.user_id=$2 AND t.revoked_at IS NULL AND t.expires_at>now()
		JOIN users u ON u.id=$2 AND u.status='active'
		WHERE c.id=$3 AND c.managed_at IS NOT NULL AND c.archived_at IS NULL AND c.access_policy IN ('protected','sensitive')
			AND (EXISTS(SELECT 1 FROM workspaces w WHERE w.id=c.workspace_id AND w.owner_user_id=u.id)
				OR EXISTS(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=c.workspace_id AND m.user_id=u.id))
		RETURNING id::text`, tokenID, userID, resourceID, serviceID, devicePublicKey, secretHash).Scan(&grantID)
	if err != nil {
		return CLIAccessGrant{}, notFound(err)
	}
	g, err := scanCLIAccessGrant(tx.QueryRow(ctx, `SELECT `+grantColumns+` FROM cli_access_grants g JOIN components c ON c.id=g.resource_id WHERE g.id=$1`, grantID))
	if err != nil {
		return CLIAccessGrant{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,workspace_id,resource_id,event_type,result) VALUES($1,$2,$3,'grant_issued','allowed')`, userID, g.WorkspaceID, g.ResourceID); err != nil {
		return CLIAccessGrant{}, err
	}
	return g, tx.Commit(ctx)
}

func (s *Postgres) GetCLIAccessGrantForBrowser(ctx context.Context, id, userID, workspaceID string) (CLIAccessGrant, error) {
	return scanCLIAccessGrant(s.pool.QueryRow(ctx, `SELECT `+grantColumns+` FROM cli_access_grants g JOIN components c ON c.id=g.resource_id AND c.workspace_id=g.workspace_id
		WHERE g.id=$1 AND g.user_id=$2 AND g.workspace_id=$3 AND g.revoked_at IS NULL AND g.expires_at>now()`, id, userID, workspaceID))
}

func (s *Postgres) ApproveCLIAccessGrant(ctx context.Context, id, userID, sessionHash string) (CLIAccessGrant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CLIAccessGrant{}, err
	}
	defer tx.Rollback(ctx)
	var grantID string
	err = tx.QueryRow(ctx, `UPDATE cli_access_grants g SET approved_at=now(),console_session_hash=$3,
			expires_at=now()+CASE g.policy_level WHEN 'sensitive' THEN interval '15 minutes' ELSE interval '1 hour' END
		FROM admin_sessions a,components c,users u,component_placements cp,nodes n,component_capabilities cc
		WHERE g.id=$1 AND g.user_id=$2 AND a.session_hash=$3 AND a.user_id=$2 AND a.expires_at>now()
			AND a.step_up_factor='webauthn_uv' AND a.step_up_at>now()-CASE g.policy_level WHEN 'sensitive' THEN interval '5 minutes' ELSE interval '15 minutes' END
			AND c.id=g.resource_id AND c.workspace_id=g.workspace_id AND c.access_policy=g.policy_level AND c.access_policy_revision=g.policy_revision
			AND cp.id=g.placement_id AND cp.component_id=c.id AND cp.legacy_service_id=g.service_id AND cp.node_id=g.node_id AND cp.target_generation=g.target_generation AND cp.status IN ('RUNNING','UNKNOWN')
			AND n.id=cp.node_id AND n.workspace_id=g.workspace_id
			AND cc.component_id=c.id AND cc.type=cp.target_type AND cc.status<>'UNAVAILABLE'
			AND u.id=$2 AND u.status='active' AND g.approved_at IS NULL AND g.revoked_at IS NULL AND g.expires_at>now()
			AND (EXISTS(SELECT 1 FROM workspaces w WHERE w.id=g.workspace_id AND w.owner_user_id=u.id)
				OR EXISTS(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=g.workspace_id AND m.user_id=u.id))
		RETURNING g.id::text`, id, userID, sessionHash).Scan(&grantID)
	if err != nil {
		return CLIAccessGrant{}, notFound(err)
	}
	g, err := scanCLIAccessGrant(tx.QueryRow(ctx, `SELECT `+grantColumns+` FROM cli_access_grants g JOIN components c ON c.id=g.resource_id WHERE g.id=$1`, grantID))
	if err != nil {
		return CLIAccessGrant{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,workspace_id,resource_id,event_type,result) VALUES($1,$2,$3,'grant_issued','allowed')`, userID, g.WorkspaceID, g.ResourceID); err != nil {
		return CLIAccessGrant{}, err
	}
	return g, tx.Commit(ctx)
}

func (s *Postgres) GetCLIAccessGrantForCLI(ctx context.Context, id, tokenID, userID string) (CLIAccessGrant, error) {
	return scanCLIAccessGrant(s.pool.QueryRow(ctx, `SELECT `+grantColumns+` FROM cli_access_grants g JOIN components c ON c.id=g.resource_id AND c.workspace_id=g.workspace_id
		WHERE g.id=$1 AND g.cli_token_id=$2 AND g.user_id=$3 AND g.revoked_at IS NULL AND g.expires_at>now()`, id, tokenID, userID))
}

func (s *Postgres) ConsumeCLIAccessGrantNonce(ctx context.Context, id, nonce, sessionServiceID string) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO cli_access_grant_nonces(grant_id,nonce)
		SELECT g.id,$2 FROM cli_access_grants g JOIN components c ON c.id=g.resource_id AND c.workspace_id=g.workspace_id
		JOIN component_placements cp ON cp.id=g.placement_id AND cp.component_id=c.id AND cp.legacy_service_id=g.service_id AND cp.node_id=g.node_id AND cp.target_generation=g.target_generation AND cp.status IN ('RUNNING','UNKNOWN')
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=g.workspace_id
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type=cp.target_type AND cc.status<>'UNAVAILABLE'
		JOIN cli_tokens t ON t.id=g.cli_token_id AND t.user_id=g.user_id AND t.revoked_at IS NULL AND t.expires_at>now()
		JOIN users u ON u.id=g.user_id AND u.status='active'
		JOIN admin_sessions a ON a.session_hash=g.console_session_hash AND a.user_id=g.user_id AND a.expires_at>now()
		WHERE g.id=$1 AND g.service_id=$3 AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL AND g.expires_at>now()
			AND c.access_policy=g.policy_level AND c.access_policy_revision=g.policy_revision AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
			AND a.step_up_factor='webauthn_uv' AND a.step_up_at>now()-CASE g.policy_level WHEN 'sensitive' THEN interval '5 minutes' ELSE interval '15 minutes' END
			AND (EXISTS(SELECT 1 FROM workspaces w WHERE w.id=g.workspace_id AND w.owner_user_id=u.id)
				OR EXISTS(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=g.workspace_id AND m.user_id=u.id))
		ON CONFLICT DO NOTHING`, id, nonce, sessionServiceID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) DeleteExpiredCLIAccessGrants(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM cli_access_grants WHERE expires_at<now()-interval '1 hour'`)
	return err
}

var _ CLIAccessGrantStore = (*Postgres)(nil)

func (s *Postgres) ValidateCLIAccessGrant(ctx context.Context, id string) error {
	var active bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM cli_access_grants g JOIN components c ON c.id=g.resource_id AND c.workspace_id=g.workspace_id
		JOIN component_placements cp ON cp.id=g.placement_id AND cp.component_id=c.id AND cp.legacy_service_id=g.service_id AND cp.node_id=g.node_id AND cp.target_generation=g.target_generation AND cp.status IN ('RUNNING','UNKNOWN')
		JOIN nodes n ON n.id=cp.node_id AND n.workspace_id=g.workspace_id
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type=cp.target_type AND cc.status<>'UNAVAILABLE'
		JOIN cli_tokens t ON t.id=g.cli_token_id AND t.user_id=g.user_id AND t.revoked_at IS NULL AND t.expires_at>now()
		JOIN users u ON u.id=g.user_id AND u.status='active'
		JOIN admin_sessions a ON a.session_hash=g.console_session_hash AND a.user_id=g.user_id AND a.expires_at>now()
		WHERE g.id=$1 AND g.approved_at IS NOT NULL AND g.revoked_at IS NULL AND g.expires_at>now()
			AND c.access_policy=g.policy_level AND c.access_policy_revision=g.policy_revision AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
			AND a.step_up_factor='webauthn_uv' AND a.step_up_at>now()-CASE g.policy_level WHEN 'sensitive' THEN interval '5 minutes' ELSE interval '15 minutes' END
			AND (EXISTS(SELECT 1 FROM workspaces w WHERE w.id=g.workspace_id AND w.owner_user_id=u.id)
				OR EXISTS(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=g.workspace_id AND m.user_id=u.id))
	)`, id).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return ErrNotFound
	}
	return nil
}
