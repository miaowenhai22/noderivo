package store

import "context"

type AccessSecurityAuditStore interface {
	RecordAccessSecurityDenial(context.Context, string, string, string, string) error
}

// reason is a fixed server-side code. It must never contain a challenge,
// credential, URL, password, CLI secret, or other user-controlled content.
func (s *Postgres) RecordAccessSecurityDenial(ctx context.Context, userID, workspaceID, event, reason string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO access_security_audits(user_id,workspace_id,event_type,result,reason)
		VALUES($1,nullif($2,'')::uuid,$3,'denied',$4)`, userID, workspaceID, event, reason)
	return err
}

var _ AccessSecurityAuditStore = (*Postgres)(nil)
