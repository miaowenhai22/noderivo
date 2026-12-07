package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

var ErrMailLimit = errors.New("mail request limit reached")

// Requests for unknown accounts take the same mail path. A reset link can only
// be redeemed for the verified, active account bound at issuance.
func (s *Postgres) IssueAccountLink(ctx context.Context, purpose, email, hash, ipKey, emailKey string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = limitAccountMail(ctx, tx, ipKey, emailKey); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO public_account_links(token_hash,purpose,email,user_id,expires_at)
 VALUES($1,$2,$3,(SELECT id FROM users WHERE $2='reset' AND lower(email)=$3 AND status='active' AND email_verified_at IS NOT NULL FOR SHARE), now()+interval '20 minutes')`, hash, purpose, email)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func limitAccountMail(ctx context.Context, tx pgx.Tx, ipKey, emailKey string) error {
	for _, scope := range []struct {
		key string
		max int
	}{{"ip:" + ipKey, 20}, {"email:" + emailKey, 4}} {
		tag, err := tx.Exec(ctx, `INSERT INTO public_mail_limits VALUES($1,now(),1) ON CONFLICT(scope_hash) DO UPDATE SET
   attempts=CASE WHEN public_mail_limits.window_start <= now()-interval '1 hour' THEN 1 ELSE public_mail_limits.attempts+1 END,
   window_start=CASE WHEN public_mail_limits.window_start <= now()-interval '1 hour' THEN now() ELSE public_mail_limits.window_start END
   WHERE public_mail_limits.window_start<=now()-interval '1 hour' OR public_mail_limits.attempts<$2`, scope.key, scope.max)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrMailLimit
		}
	}
	return nil
}

func (s *Postgres) RecoveryEmail(ctx context.Context, user string) (string, error) {
	var email string
	err := s.pool.QueryRow(ctx, `SELECT CASE WHEN email_verified_at IS NOT NULL THEN email ELSE '' END FROM users WHERE id=$1 AND status='active'`, user).Scan(&email)
	return email, notFound(err)
}

func (s *Postgres) IssueRecoveryBinding(ctx context.Context, user, email, password, hash, ipKey, emailKey string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = limitAccountMail(ctx, tx, ipKey, emailKey); err != nil {
		return err
	}
	var pwd string
	if err = tx.QueryRow(ctx, `SELECT password_hash FROM users WHERE id=$1 AND status='active' FOR UPDATE`, user).Scan(&pwd); err != nil {
		return notFound(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(pwd), []byte(password)) != nil {
		return ErrInvalidCredentials
	}
	if _, err = tx.Exec(ctx, `DELETE FROM public_account_links WHERE user_id=$1 AND purpose='bind'`, user); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO public_account_links(token_hash,purpose,email,user_id,expires_at) VALUES($1,'bind',$2,$3,now()+interval '20 minutes')`, hash, email, user); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) ConfirmRecoveryBinding(ctx context.Context, user, token string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked, email string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND status='active' FOR UPDATE`, user).Scan(&locked); err != nil {
		return notFound(err)
	}
	if err = tx.QueryRow(ctx, `DELETE FROM public_account_links WHERE token_hash=$1 AND user_id=$2 AND purpose='bind' AND expires_at>now() RETURNING email`, token, user).Scan(&email); err != nil {
		return notFound(err)
	}
	// The email-change trigger clears verification and invalidates old links.
	if _, err = tx.Exec(ctx, `UPDATE users SET email=$2,updated_at=now() WHERE id=$1`, user, email); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE users SET email_verified_at=now() WHERE id=$1`, user); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func revokeRecoveredCredentials(ctx context.Context, tx pgx.Tx, user, reason string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id=$1`, user); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE cli_tokens SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, user); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,event_type,result,reason) VALUES($1,'recovery_completed','allowed',$2)`, user, reason)
	return err
}

func (s *Postgres) RecoverAdminPassword(ctx context.Context, username, passwordHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var user string
	if err = tx.QueryRow(ctx, `UPDATE users SET password_hash=$2,updated_at=now() WHERE username=$1 AND role='admin' AND status='active' RETURNING id::text`, username, passwordHash).Scan(&user); err != nil {
		return notFound(err)
	}
	if err = revokeRecoveredCredentials(ctx, tx, user, "controller_host_password_reset"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) CompleteAccountLink(ctx context.Context, purpose, token, username, passwordHash string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var email, user string
	err = tx.QueryRow(ctx, `SELECT email,coalesce(user_id::text,'') FROM public_account_links WHERE token_hash=$1 AND purpose=$2 AND expires_at>now()`, token, purpose).Scan(&email, &user)
	if err != nil {
		return "", notFound(err)
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,55))`, email); err != nil {
		return "", err
	}
	// Administrative changes also lock the user before invalidating their links.
	if user != "" {
		if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 FOR UPDATE`, user).Scan(&user); err != nil {
			return "", notFound(err)
		}
	}
	err = tx.QueryRow(ctx, `DELETE FROM public_account_links WHERE token_hash=$1 AND purpose=$2 AND expires_at>now() RETURNING email,coalesce(user_id::text,'')`, token, purpose).Scan(&email, &user)
	if err != nil {
		return "", notFound(err)
	}
	if purpose == "signup" {
		// Unique email and username constraints also serialize independent links.
		err = tx.QueryRow(ctx, `INSERT INTO users(username,email,password_hash,email_verified_at,role,status) VALUES($1,$2,$3,now(),'user','active') RETURNING id::text`, username, email, passwordHash).Scan(&user)
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO workspaces(owner_user_id,name) VALUES($1,left($2,94)||' 的工作空间')`, user, username)
		}
	} else if purpose == "reset" {
		if user == "" {
			return "", ErrNotFound
		}
		err = tx.QueryRow(ctx, `UPDATE users SET password_hash=$1,updated_at=now() WHERE id=$2 AND lower(email)=$3 AND email_verified_at IS NOT NULL AND status='active' RETURNING id::text`, passwordHash, user, email).Scan(&user)
		if err == nil {
			err = revokeRecoveredCredentials(ctx, tx, user, "verified_email_password_reset")
		}
	} else {
		return "", ErrNotFound
	}
	if err != nil {
		return "", notFound(err)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM public_account_links WHERE email=$1 AND purpose=$2`, email, purpose); err != nil {
		return "", err
	}
	return user, tx.Commit(ctx)
}

func (s *Postgres) CleanupPublicAccounts(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM public_account_links WHERE expires_at<now()`); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM public_mail_limits WHERE window_start<now()-interval '1 hour'`)
	return err
}

// Fixed UTC hours persist across Controller restarts. Only operator-designated
// official routes invoke this operation.
func (s *Postgres) AdmitOfficialHour(ctx context.Context, workspace string, limit int) (bool, error) {
	var count int
	err := s.pool.QueryRow(WithWorkspace(ctx, workspace), `INSERT INTO official_gateway_hours VALUES($1,date_trunc('hour',now(),'UTC'),1)
 ON CONFLICT(workspace_id) DO UPDATE SET starts=CASE WHEN official_gateway_hours.window_start>=excluded.window_start THEN official_gateway_hours.starts+1 ELSE 1 END,window_start=greatest(official_gateway_hours.window_start,excluded.window_start)
 WHERE official_gateway_hours.window_start<excluded.window_start OR official_gateway_hours.starts<$2 RETURNING starts`, workspace, limit).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Postgres) AccountLinkValid(ctx context.Context, purpose, hash string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public_account_links WHERE token_hash=$1 AND purpose=$2 AND expires_at>now() AND (purpose='signup' OR user_id IS NOT NULL))`, hash, purpose).Scan(&ok)
	return ok, err
}
