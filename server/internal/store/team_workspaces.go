package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/miaonex/noderivo/server/internal/domain"
)

var ErrWorkspaceConflict = errors.New("workspace operation conflicts with current state")

type ManagedWorkspace struct {
	CanDelete       bool   `json:"can_delete"`
	EnabledProfiles int    `json:"enabled_profiles"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	OwnerID         string `json:"owner_id"`
	OwnerName       string `json:"owner_name"`
	OwnerStatus     string `json:"owner_status"`
}

type WorkspaceGovernanceStore interface {
	DeleteUnusedWorkspace(context.Context, string, string) error
	FreezeWorkspaceOwner(context.Context, string, string, string) (domain.User, error)
	ManagedWorkspaces(context.Context, string) ([]ManagedWorkspace, error)
	CreateWorkspace(context.Context, string, string, string, string) (string, error)
	ChangeWorkspaceOwner(context.Context, string, string, string, string, string, string) (string, error)
}

func (s *Postgres) ManagedWorkspaces(ctx context.Context, admin string) ([]ManagedWorkspace, error) {
	rows, err := s.pool.Query(WithWorkspace(ctx, ""), `SELECT
		(SELECT count(*) FROM resource_http_profiles p WHERE p.workspace_id=w.id AND p.enabled),
		w.never_used,w.id::text,w.name,u.id::text,u.username,u.status FROM workspaces w JOIN users u ON u.id=w.owner_user_id
		WHERE EXISTS(SELECT 1 FROM users WHERE id=$1 AND role='admin' AND status='active') ORDER BY w.name,w.id`, admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ManagedWorkspace{}
	for rows.Next() {
		var item ManagedWorkspace
		if err := rows.Scan(&item.EnabledProfiles, &item.CanDelete, &item.ID, &item.Name, &item.OwnerID, &item.OwnerName, &item.OwnerStatus); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Postgres) CreateWorkspace(ctx context.Context, admin, owner, name, request string) (string, error) {
	tx, err := s.pool.Begin(WithWorkspace(ctx, ""))
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var id, originalOwner, originalName string
	// Serialize duplicate submissions; replay compares the original creation payload even after a rename or transfer.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, request); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `SELECT coalesce(workspace_id::text,''),new_owner::text,detail FROM workspace_governance_events WHERE actor_id=$1 AND request_id=$2`, admin, request).Scan(&id, &originalOwner, &originalName)
	if err == nil {
		if id == "" || owner != originalOwner || name != originalName {
			return "", ErrWorkspaceConflict
		}
		return id, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	var activeID string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND status='active' FOR SHARE`, owner).Scan(&activeID); err != nil {
		return "", notFound(err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO workspaces(owner_user_id,name) SELECT $2,$3 FROM users WHERE id=$1 AND role='admin' AND status='active' RETURNING id::text`, admin, owner, name).Scan(&id)
	if err != nil {
		return "", notFound(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO workspace_governance_events(workspace_id,action,actor_id,new_owner,detail,request_id) VALUES($1,'create',$2,$3,$4,$5)`, id, admin, owner, name, request); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// Offers require an existing member. Acceptance retains the former owner as a member;
// administrative recovery removes them and invalidates their workspace grants.
func (s *Postgres) ChangeWorkspaceOwner(ctx context.Context, workspace, actor, action, target, reason, expectedOwner string) (string, error) {
	tx, err := s.pool.Begin(WithWorkspace(ctx, ""))
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var old, offered, role string
	err = tx.QueryRow(ctx, `SELECT w.owner_user_id::text,coalesce(w.next_owner_id::text,''),u.role FROM workspaces w JOIN users u ON u.id=$2 AND u.status='active' WHERE w.id=$1 FOR UPDATE OF w`, workspace, actor).Scan(&old, &offered, &role)
	if err != nil {
		return "", notFound(err)
	}
	switch action {
	case "cancel":
		if actor != old || offered == "" {
			return "", ErrWorkspaceConflict
		}
		target = offered
		_, err = tx.Exec(ctx, `UPDATE workspaces SET next_owner_id=NULL WHERE id=$1`, workspace)
	case "offer", "accept", "recover":
		if action == "accept" {
			target = actor
		}
		if target == old || (action == "offer" && actor != old) || (action == "accept" && actor != offered) || (action == "recover" && (role != "admin" || reason == "" || expectedOwner != old)) {
			return "", ErrWorkspaceConflict
		}
		var eligible string
		err = tx.QueryRow(ctx, `SELECT u.id::text FROM users u WHERE u.id=$1 AND u.status='active' AND ($3 OR EXISTS (SELECT 1 FROM workspace_memberships WHERE workspace_id=$2 AND user_id=u.id)) FOR SHARE`, target, workspace, action == "recover").Scan(&eligible)
		if err != nil {
			return "", notFound(err)
		}
		if action == "offer" {
			_, err = tx.Exec(ctx, `UPDATE workspaces SET next_owner_id=$2 WHERE id=$1`, workspace, target)
		} else {
			// HTTP profiles carry the approving owner's identity. Require explicit confirmation by the successor.
			if _, err = tx.Exec(ctx, `UPDATE resource_http_profiles SET enabled=false,revision=revision+1,updated_at=now() WHERE workspace_id=$1 AND enabled`, workspace); err != nil {
				return "", err
			}
			if _, err = tx.Exec(ctx, `DELETE FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2`, workspace, target); err != nil {
				return "", err
			}
			if action == "accept" {
				if _, err = tx.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, workspace, old); err != nil {
					return "", err
				}
			} else if _, err = tx.Exec(ctx, `UPDATE cli_access_grants SET revoked_at=now() WHERE workspace_id=$1 AND user_id=$2 AND revoked_at IS NULL`, workspace, old); err != nil {
				return "", err
			}
			_, err = tx.Exec(ctx, `UPDATE workspaces SET owner_user_id=$2,next_owner_id=NULL WHERE id=$1`, workspace, target)
		}
	default:
		return "", ErrWorkspaceConflict
	}
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO workspace_governance_events(workspace_id,action,actor_id,previous_owner,new_owner,detail) VALUES($1,$2,$3,$4,$5,$6)`, workspace, action, actor, old, target, reason); err != nil {
		return "", err
	}
	return old, tx.Commit(ctx)
}

func (s *Postgres) DeleteUnusedWorkspace(ctx context.Context, admin, workspace string) error {
	tx, err := s.pool.Begin(WithWorkspace(ctx, ""))
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var unused bool
	err = tx.QueryRow(ctx, `SELECT w.never_used FROM workspaces w JOIN users u ON u.id=$1 AND u.role='admin' AND u.status='active' WHERE w.id=$2 FOR UPDATE OF w FOR SHARE OF u`, admin, workspace).Scan(&unused)
	if err != nil {
		return notFound(err)
	}
	if !unused {
		return ErrWorkspaceConflict
	}
	receipt, err := tx.Exec(ctx, `UPDATE workspace_governance_events SET workspace_id=NULL, deleted_workspace_id=$1,deleted_by=$2,deleted_at=now() WHERE workspace_id=$1 AND action='create'`, workspace, admin)
	if err != nil {
		return err
	}
	if receipt.RowsAffected() == 0 {
		// Account provisioning creates a default workspace without a creation request.
		_, err = tx.Exec(ctx, `INSERT INTO workspace_governance_events(action,actor_id,previous_owner,detail,deleted_workspace_id,deleted_by,deleted_at)
            SELECT 'delete_unused',$1,owner_user_id,name,id,$1,now() FROM workspaces WHERE id=$2`, admin, workspace)
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, workspace); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
