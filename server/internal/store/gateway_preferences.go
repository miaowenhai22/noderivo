package store

import "context"

// An empty origin inherits the next level of routing policy.
type GatewayPreferences struct {
	Default string            `json:"default"`
	Nodes   map[string]string `json:"nodes"`
}

type WorkspaceSettingsStore interface {
	GatewayPreferences(context.Context, string) (GatewayPreferences, error)
	EffectiveGatewayOrigin(context.Context, string, string) (string, error)
	SetGatewayOrigin(context.Context, string, string, string, string) error
	RenameWorkspace(context.Context, string, string, string) error
}

func (s *Postgres) GatewayPreferences(ctx context.Context, workspace string) (GatewayPreferences, error) {
	p := GatewayPreferences{Nodes: map[string]string{}}
	rows, err := s.pool.Query(WithWorkspace(ctx, workspace), `SELECT w.gateway_origin,coalesce(n.id::text,''),coalesce(n.gateway_origin,'')
	FROM workspaces w LEFT JOIN nodes n ON n.workspace_id=w.id AND n.gateway_origin<>'' WHERE w.id=$1`, workspace)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, origin string
		if err := rows.Scan(&p.Default, &id, &origin); err != nil {
			return p, err
		}
		if id != "" {
			p.Nodes[id] = origin
		}
	}
	return p, rows.Err()
}

func (s *Postgres) EffectiveGatewayOrigin(ctx context.Context, workspace, node string) (string, error) {
	var origin string
	err := s.pool.QueryRow(WithWorkspace(ctx, workspace), `SELECT coalesce(nullif(n.gateway_origin,''),w.gateway_origin) FROM nodes n JOIN workspaces w ON n.workspace_id=w.id WHERE w.id=$1 AND n.id=$2`, workspace, node).Scan(&origin)
	return origin, notFound(err)
}

func (s *Postgres) SetGatewayOrigin(ctx context.Context, workspace, owner, node, origin string) error {
	ctx = WithWorkspace(ctx, workspace)
	if node == "" {
		tag, err := s.pool.Exec(ctx, `UPDATE workspaces SET gateway_origin=$3 WHERE id=$1 AND owner_user_id=$2`, workspace, owner, origin)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE nodes n SET gateway_origin=$4 FROM workspaces w WHERE n.workspace_id=w.id AND w.id=$1 AND w.owner_user_id=$2 AND n.id=$3`, workspace, owner, node, origin)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
func (s *Postgres) RenameWorkspace(ctx context.Context, workspace, owner, name string) error {
	tag, err := s.pool.Exec(WithWorkspace(ctx, workspace), `UPDATE workspaces SET name=$3 WHERE id=$1 AND owner_user_id=$2`, workspace, owner, name)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// GatewayWorkspace resolves only the authenticated Agent's own node.
func (s *Postgres) GatewayWorkspace(ctx context.Context, node string) (string, error) {
	var workspace string
	err := s.pool.QueryRow(ctx, "SELECT workspace_id::text FROM nodes WHERE id=$1", node).Scan(&workspace)
	return workspace, notFound(err)
}
