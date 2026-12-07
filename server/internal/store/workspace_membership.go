package store

import (
	"context"
)

type WorkspaceAccess struct {
	EnabledProfiles int    `json:"enabled_profiles"`
	LastRecovery    string `json:"last_recovery,omitempty"`
	NextOwner       string `json:"next_owner_id,omitempty"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	Role            string `json:"role"`
}

type WorkspaceMember struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

// These queries use an explicit system scope to find all memberships of one
// authenticated user. Each mutation also checks the Workspace owner in SQL.
func (s *Postgres) ListAccessibleWorkspaces(ctx context.Context, userID string) ([]WorkspaceAccess, error) {
	rows, err := s.pool.Query(WithWorkspace(ctx, ""), `SELECT
		(SELECT count(*) FROM resource_http_profiles p WHERE p.workspace_id=w.id AND p.enabled),
		coalesce((SELECT concat(e.created_at,' · ',a.username,' · ',e.detail)
			FROM workspace_governance_events e JOIN users a ON a.id=e.actor_id
			WHERE e.workspace_id=w.id AND e.action='recover' ORDER BY e.id DESC LIMIT 1),''),
		w.id::text,w.name,coalesce(w.next_owner_id::text,''),
		CASE WHEN w.owner_user_id=$1 THEN 'owner' ELSE 'member' END
		FROM workspaces w JOIN users u ON u.id=$1 AND u.status='active'
		WHERE w.owner_user_id=u.id OR EXISTS
			(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=w.id AND m.user_id=u.id)
		ORDER BY CASE WHEN w.owner_user_id=u.id THEN 0 ELSE 1 END,w.name,w.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]WorkspaceAccess, 0)
	for rows.Next() {
		var item WorkspaceAccess
		if err := rows.Scan(&item.EnabledProfiles, &item.LastRecovery, &item.ID, &item.Name, &item.NextOwner, &item.Role); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Postgres) SetSessionWorkspace(ctx context.Context, sessionHash, userID, workspaceID string) error {
	tag, err := s.pool.Exec(WithWorkspace(ctx, ""), `WITH switched AS (UPDATE admin_sessions s SET active_workspace_id=$3
		WHERE s.session_hash=$1 AND s.user_id=$2 AND s.expires_at>now()
		AND EXISTS (SELECT 1 FROM users u JOIN workspaces w ON w.id=$3
			WHERE u.id=$2 AND u.status='active' AND (w.owner_user_id=u.id OR EXISTS
				(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=w.id AND m.user_id=u.id))) RETURNING user_id)
 UPDATE users SET last_workspace_id=$3 FROM switched WHERE users.id=switched.user_id`, sessionHash, userID, workspaceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Postgres) ListWorkspaceMembers(ctx context.Context, workspaceID, requesterID string) ([]WorkspaceMember, error) {
	var allowed bool
	if err := s.pool.QueryRow(WithWorkspace(ctx, ""), `SELECT EXISTS (SELECT 1 FROM workspaces w JOIN users u ON u.id=$2 AND u.status='active'
		WHERE w.id=$1 AND (w.owner_user_id=u.id OR EXISTS
			(SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=w.id AND m.user_id=u.id)))`, workspaceID, requesterID).Scan(&allowed); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(WithWorkspace(ctx, ""), `SELECT u.id::text,u.username,'owner' FROM workspaces w
		JOIN users u ON u.id=w.owner_user_id WHERE w.id=$1
		UNION ALL SELECT u.id::text,u.username,'member' FROM workspace_memberships m
		JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=$1
		ORDER BY 3,2`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]WorkspaceMember, 0)
	for rows.Next() {
		var item WorkspaceMember
		if err := rows.Scan(&item.UserID, &item.Username, &item.Role); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Postgres) AddWorkspaceMember(ctx context.Context, workspaceID, ownerID, username string) (WorkspaceMember, error) {
	var item WorkspaceMember
	tx, err := s.pool.Begin(WithWorkspace(ctx, ""))
	if err != nil {
		return item, err
	}
	defer tx.Rollback(ctx)
	var locked string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE id=$1 AND owner_user_id=$2 FOR UPDATE`, workspaceID, ownerID).Scan(&locked); err != nil {
		return item, notFound(err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id)
		SELECT w.id,u.id FROM workspaces w JOIN users u ON u.username=$3 AND u.status='active'
		WHERE w.id=$1 AND w.owner_user_id=$2 AND u.id<>w.owner_user_id
		ON CONFLICT (workspace_id,user_id) DO UPDATE SET user_id=EXCLUDED.user_id
		RETURNING user_id::text`, workspaceID, ownerID, username).Scan(&item.UserID)
	if err != nil {
		return WorkspaceMember{}, notFound(err)
	}
	item.Username = username
	item.Role = "member"
	return item, tx.Commit(ctx)
}

func (s *Postgres) RemoveWorkspaceMember(ctx context.Context, workspaceID, ownerID, memberID string) error {
	tx, err := s.pool.Begin(WithWorkspace(ctx, ""))
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE id=$1 AND owner_user_id=$2 FOR UPDATE`, workspaceID, ownerID).Scan(&locked); err != nil {
		return notFound(err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM workspace_memberships m USING workspaces w
		WHERE m.workspace_id=$1 AND m.user_id=$3 AND w.id=m.workspace_id AND w.owner_user_id=$2`, workspaceID, ownerID, memberID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err = tx.Exec(ctx, `UPDATE cli_access_grants SET revoked_at=now() WHERE workspace_id=$1 AND user_id=$2 AND revoked_at IS NULL`, workspaceID, memberID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE workspaces SET next_owner_id=NULL WHERE id=$1 AND next_owner_id=$2`, workspaceID, memberID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var _ interface {
	ListAccessibleWorkspaces(context.Context, string) ([]WorkspaceAccess, error)
	SetSessionWorkspace(context.Context, string, string, string) error
	ListWorkspaceMembers(context.Context, string, string) ([]WorkspaceMember, error)
	AddWorkspaceMember(context.Context, string, string, string) (WorkspaceMember, error)
	RemoveWorkspaceMember(context.Context, string, string, string) error
} = (*Postgres)(nil)
