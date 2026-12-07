package store

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
	"golang.org/x/crypto/bcrypt"
)

// BootstrapAdmin imports the qualified single-admin identity exactly once.
// Subsequent starts never replace the persisted password or username.
func BootstrapAdmin(ctx context.Context, pool *pgxpool.Pool, username, passwordHash string) error {
	return database.BootstrapAdmin(ctx, pool, username, passwordHash)
}

func (s *Postgres) AuthenticateUser(ctx context.Context, username string) (domain.User, string, error) {
	var user domain.User
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT u.id::text,u.username,coalesce(u.email,''),u.password_hash,u.role,u.status,coalesce(w.id::text,''),CASE WHEN w.owner_user_id=u.id THEN 'owner' WHEN w.id IS NOT NULL THEN 'member' ELSE '' END,u.created_at,u.updated_at
		FROM users u LEFT JOIN LATERAL noderivo_user_workspace(u.id,NULL) w ON true WHERE u.username=$1 AND u.status='active'`, username).Scan(
		&user.ID, &user.Username, &user.Email, &hash, &user.Role, &user.Status, &user.WorkspaceID, &user.WorkspaceRole, &user.CreatedAt, &user.UpdatedAt)
	return user, hash, notFound(err)
}

const userColumns = `u.id::text,u.username,coalesce(u.email,''),u.role,u.status,coalesce(w.id::text,''),u.created_at,u.updated_at`

func scanUser(row interface{ Scan(...any) error }) (domain.User, error) {
	var user domain.User
	err := row.Scan(&user.ID, &user.Username, &user.Email, &user.Role, &user.Status, &user.WorkspaceID, &user.CreatedAt, &user.UpdatedAt)
	return user, notFound(err)
}

func (s *Postgres) getUser(ctx context.Context, id string) (domain.User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users u LEFT JOIN LATERAL noderivo_user_workspace(u.id,NULL) w ON true WHERE u.id=$1`, id))
}

func (s *Postgres) ListUsers(ctx context.Context) ([]domain.User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users u LEFT JOIN LATERAL noderivo_user_workspace(u.id,NULL) w ON true ORDER BY u.created_at,u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.User, 0)
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, user)
	}
	return items, rows.Err()
}

func (s *Postgres) CreateUser(ctx context.Context, username, email, hash string) (domain.User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO users(username,email,password_hash,role,status) VALUES($1,nullif($2,''),$3,'user','active') RETURNING id::text`, username, email, hash).Scan(&id); err != nil {
		return domain.User{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspaces(owner_user_id,name) VALUES($1,left($2,94)||' 的工作空间')`, id, username); err != nil {
		return domain.User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.User{}, err
	}
	return s.getUser(ctx, id)
}

func (s *Postgres) SetUserEmail(ctx context.Context, id, email string) (domain.User, error) {
	var updatedID string
	if err := s.pool.QueryRow(ctx, `UPDATE users SET email=nullif($2,''),updated_at=now() WHERE id=$1 AND role='user' RETURNING id::text`, id, email).Scan(&updatedID); err != nil {
		return domain.User{}, notFound(err)
	}
	return s.getUser(ctx, updatedID)
}

func (s *Postgres) SetUserStatus(ctx context.Context, id, status string) (domain.User, error) {
	return s.setStatus(ctx, id, status, "", "")
}

func (s *Postgres) FreezeWorkspaceOwner(ctx context.Context, admin, id, reason string) (domain.User, error) {
	return s.setStatus(WithWorkspace(ctx, ""), id, "disabled", admin, reason)
}
func (s *Postgres) setStatus(ctx context.Context, id, status, admin, reason string) (domain.User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if status == "disabled" {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND role='user' FOR UPDATE`, id).Scan(&locked); err != nil {
			return domain.User{}, notFound(err)
		}
		var owns bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE owner_user_id=$1)`, id).Scan(&owns); err != nil {
			return domain.User{}, err
		}
		if admin != "" {
			var allowed bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND role='admin' AND status='active')`, admin).Scan(&allowed); err != nil {
				return domain.User{}, err
			}
			if !allowed || !owns || reason == "" {
				return domain.User{}, ErrWorkspaceConflict
			}
			if _, err := tx.Exec(ctx, `INSERT INTO workspace_governance_events(workspace_id,action,actor_id,previous_owner,detail) SELECT id,'freeze_owner',$1,$2,$3 FROM workspaces WHERE owner_user_id=$2`, admin, id, reason); err != nil {
				return domain.User{}, err
			}
		} else if owns {
			return domain.User{}, ErrWorkspaceConflict
		}
	}
	var updatedID string
	if err := tx.QueryRow(ctx, `UPDATE users SET status=$2,updated_at=now() WHERE id=$1 AND role='user' RETURNING id::text`, id, status).Scan(&updatedID); err != nil {
		return domain.User{}, notFound(err)
	}
	if status == "disabled" {
		if _, err = tx.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id=$1`, id); err != nil {
			return domain.User{}, err
		}
		if _, err = tx.Exec(ctx, `UPDATE cli_tokens SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, id); err != nil {
			return domain.User{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.User{}, err
	}
	return s.getUser(ctx, id)
}

func (s *Postgres) ResetUserPassword(ctx context.Context, id, hash string) (domain.User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var updatedID string
	if err := tx.QueryRow(ctx, `UPDATE users SET password_hash=$2,updated_at=now() WHERE id=$1 AND role='user' RETURNING id::text`, id, hash).Scan(&updatedID); err != nil {
		return domain.User{}, notFound(err)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id=$1`, id); err != nil {
		return domain.User{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE cli_tokens SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, id); err != nil {
		return domain.User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.User{}, err
	}
	return s.getUser(ctx, id)
}

func (s *Postgres) ChangePassword(ctx context.Context, id, currentPassword, newHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var oldHash string
	if err := tx.QueryRow(ctx, `SELECT password_hash FROM users WHERE id=$1 AND status='active' FOR UPDATE`, id).Scan(&oldHash); err != nil {
		return notFound(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(oldHash), []byte(currentPassword)) != nil {
		return ErrInvalidCredentials
	}
	if _, err = tx.Exec(ctx, `UPDATE users SET password_hash=$2,updated_at=now() WHERE id=$1`, id, newHash); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cli_tokens SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) ListTunnelAudits(ctx context.Context, limit int) ([]domain.TunnelAudit, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text,coalesce(resource_name,''),coalesce(resource_action,''),status,user_name,started_at FROM tunnel_audits ORDER BY started_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.TunnelAudit, 0)
	for rows.Next() {
		var item domain.TunnelAudit
		if err := rows.Scan(&item.ID, &item.ResourceName, &item.Action, &item.Status, &item.UserName, &item.StartedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
