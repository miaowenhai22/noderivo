package store

import (
	"context"
	"errors"
)

type AccessPolicy struct {
	ResourceID  string `json:"resource_id"`
	Level       string `json:"level"`
	Revision    int64  `json:"revision"`
	WorkspaceID string `json:"-"`
}

type AccessPolicyStore interface {
	GetResourceAccessPolicy(context.Context, string) (AccessPolicy, error)
	SetResourceAccessPolicy(context.Context, string, string, string) (AccessPolicy, error)
	GetServiceAccessPolicy(context.Context, string) (string, error)
	ResourceServiceIDs(context.Context, string) ([]string, error)
}

func validAccessPolicy(value string) bool {
	return value == "standard" || value == "protected" || value == "sensitive"
}

func (s *Postgres) GetResourceAccessPolicy(ctx context.Context, resourceID string) (AccessPolicy, error) {
	var out AccessPolicy
	err := s.pool.QueryRow(ctx, `SELECT id::text,workspace_id::text,access_policy,access_policy_revision FROM components WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL`, resourceID).Scan(&out.ResourceID, &out.WorkspaceID, &out.Level, &out.Revision)
	return out, notFound(err)
}

func (s *Postgres) SetResourceAccessPolicy(ctx context.Context, resourceID, userID, level string) (AccessPolicy, error) {
	if !validAccessPolicy(level) {
		return AccessPolicy{}, errors.New("invalid access policy")
	}
	var out AccessPolicy
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AccessPolicy{}, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `UPDATE components c SET access_policy=$3,access_policy_revision=c.access_policy_revision+1,updated_at=now()
		FROM workspaces w WHERE c.id=$1 AND c.workspace_id=w.id AND w.owner_user_id=$2
			AND c.managed_at IS NOT NULL AND c.archived_at IS NULL AND c.access_policy<>$3
		RETURNING c.id::text,c.workspace_id::text,c.access_policy,c.access_policy_revision`, resourceID, userID, level).Scan(&out.ResourceID, &out.WorkspaceID, &out.Level, &out.Revision)
	if err != nil {
		return AccessPolicy{}, notFound(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,workspace_id,resource_id,event_type,result,reason)
		VALUES($1,$2,$3,'policy_changed','allowed',$4)`, userID, out.WorkspaceID, out.ResourceID, level); err != nil {
		return AccessPolicy{}, err
	}
	return out, tx.Commit(ctx)
}

func (s *Postgres) GetServiceAccessPolicy(ctx context.Context, serviceID string) (string, error) {
	var level string
	err := s.pool.QueryRow(ctx, `SELECT c.access_policy FROM component_placements p
		JOIN components c ON c.id=p.component_id AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
		JOIN nodes n ON n.id=p.node_id AND n.workspace_id=c.workspace_id
		JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type=p.target_type AND cc.status<>'UNAVAILABLE'
		WHERE p.legacy_service_id=$1 AND p.status IN ('RUNNING','UNKNOWN')`, serviceID).Scan(&level)
	return level, notFound(err)
}

func (s *Postgres) ResourceServiceIDs(ctx context.Context, resourceID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT service_id::text FROM (
		SELECT cc.legacy_service_id AS service_id FROM component_capabilities cc WHERE cc.component_id=$1
		UNION SELECT cp.legacy_service_id AS service_id FROM component_placements cp WHERE cp.component_id=$1
	) linked JOIN components c ON c.id=$1 WHERE c.managed_at IS NOT NULL AND c.archived_at IS NULL AND service_id IS NOT NULL`, resourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

var _ AccessPolicyStore = (*Postgres)(nil)
