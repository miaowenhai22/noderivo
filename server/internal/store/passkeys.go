package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

var ErrLastPasskey = errors.New("last Passkey cannot be revoked")
var ErrPasskeyStepUpRequired = errors.New("recent Passkey step-up required")

type PasskeyRecord struct {
	ID         []byte              `json:"-"`
	Name       string              `json:"name"`
	Credential webauthn.Credential `json:"-"`
	CreatedAt  time.Time           `json:"created_at"`
	LastUsedAt *time.Time          `json:"last_used_at,omitempty"`
}

type PasskeyStore interface {
	ListPasskeys(context.Context, string) ([]PasskeyRecord, error)
	SavePasskey(context.Context, string, string, string, webauthn.Credential) ([]string, error)
	RecoverPasskeys(context.Context, string, string) error
	UpdatePasskey(context.Context, string, webauthn.Credential) error
	RevokePasskey(context.Context, string, []byte) error
	CreatePasskeyChallenge(context.Context, string, string, string, any, time.Time) (string, error)
	ConsumePasskeyChallenge(context.Context, string, string, string, string) ([]byte, error)
	MarkPasskeyStepUp(context.Context, string, string, []byte) error
	DeleteExpiredPasskeyChallenges(context.Context) error
}

func (s *Postgres) ListPasskeys(ctx context.Context, userID string) ([]PasskeyRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT credential_id,name,credential,created_at,last_used_at FROM passkey_credentials WHERE user_id=$1 AND revoked_at IS NULL ORDER BY created_at,credential_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PasskeyRecord
	for rows.Next() {
		var item PasskeyRecord
		var data []byte
		if err := rows.Scan(&item.ID, &item.Name, &data, &item.CreatedAt, &item.LastUsedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &item.Credential); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Postgres) SavePasskey(ctx context.Context, userID, sessionHash, name string, credential webauthn.Credential) ([]string, error) {
	credential.Attestation = webauthn.CredentialAttestation{}
	data, err := json.Marshal(credential)
	if err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Serialize first enrollment so concurrent registrations cannot silently
	// replace the initial recovery set or produce two first credentials.
	var locked string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND status='active' FOR UPDATE`, userID).Scan(&locked); err != nil {
		return nil, notFound(err)
	}
	var existing int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM passkey_credentials WHERE user_id=$1 AND revoked_at IS NULL`, userID).Scan(&existing); err != nil {
		return nil, err
	}
	if existing > 0 {
		var verified bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM admin_sessions WHERE session_hash=$1 AND user_id=$2 AND step_up_factor='webauthn_uv' AND step_up_at>now()-interval '5 minutes' AND expires_at>now())`, sessionHash, userID).Scan(&verified); err != nil {
			return nil, err
		}
		if !verified {
			return nil, ErrPasskeyStepUpRequired
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO passkey_credentials(credential_id,user_id,name,credential) VALUES($1,$2,$3,$4)`, credential.ID, userID, name, data); err != nil {
		return nil, err
	}
	var recoveryCodes []string
	if existing == 0 {
		for i := 0; i < 10; i++ {
			bytes := make([]byte, 20)
			if _, err = rand.Read(bytes); err != nil {
				return nil, err
			}
			code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(bytes)
			hash := sha256.Sum256([]byte(code))
			if _, err = tx.Exec(ctx, `INSERT INTO passkey_recovery_codes(user_id,code_hash) VALUES($1,$2)`, userID, hash[:]); err != nil {
				return nil, err
			}
			recoveryCodes = append(recoveryCodes, code)
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,event_type,result) VALUES($1,'passkey_registered','allowed')`, userID); err != nil {
		return nil, err
	}
	return recoveryCodes, tx.Commit(ctx)
}

func (s *Postgres) RecoverPasskeys(ctx context.Context, userID, code string) error {
	code = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	if len(code) != 32 {
		return ErrNotFound
	}
	if _, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(code); err != nil {
		return ErrNotFound
	}
	hash := sha256.Sum256([]byte(code))
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND status='active' FOR UPDATE`, userID).Scan(&locked); err != nil {
		return notFound(err)
	}
	tag, err := tx.Exec(ctx, `UPDATE passkey_recovery_codes SET consumed_at=now() WHERE user_id=$1 AND code_hash=$2 AND consumed_at IS NULL`, userID, hash[:])
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	if _, err = tx.Exec(ctx, `UPDATE passkey_credentials SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM passkey_recovery_codes WHERE user_id=$1`, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE admin_sessions SET step_up_at=NULL,step_up_factor=NULL WHERE user_id=$1`, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cli_access_grants SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,event_type,result) VALUES($1,'recovery_completed','allowed')`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) UpdatePasskey(ctx context.Context, userID string, credential webauthn.Credential) error {
	credential.Attestation = webauthn.CredentialAttestation{}
	data, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE passkey_credentials SET credential=$3,last_used_at=now()
		WHERE user_id=$1 AND credential_id=$2 AND revoked_at IS NULL
			AND (coalesce((passkey_credentials.credential->'authenticator'->>'signCount')::bigint,0)=0 AND $4::bigint=0
				OR coalesce((passkey_credentials.credential->'authenticator'->>'signCount')::bigint,0)<$4::bigint)`, userID, credential.ID, data, credential.Authenticator.SignCount)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Postgres) RevokePasskey(ctx context.Context, userID string, credentialID []byte) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1 AND status='active' FOR UPDATE`, userID).Scan(&locked); err != nil {
		return notFound(err)
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM passkey_credentials WHERE user_id=$1 AND revoked_at IS NULL`, userID).Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return ErrLastPasskey
	}
	tag, err := tx.Exec(ctx, `UPDATE passkey_credentials SET revoked_at=now() WHERE user_id=$1 AND credential_id=$2 AND revoked_at IS NULL`, userID, credentialID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE admin_sessions SET step_up_at=NULL,step_up_factor=NULL WHERE user_id=$1`, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,event_type,result) VALUES($1,'passkey_revoked','allowed')`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) CreatePasskeyChallenge(ctx context.Context, userID, sessionHash, purpose string, ceremony any, expires time.Time) (string, error) {
	data, err := json.Marshal(ceremony)
	if err != nil {
		return "", err
	}
	var id string
	err = s.pool.QueryRow(ctx, `INSERT INTO passkey_challenges(user_id,session_hash,purpose,ceremony,expires_at) VALUES($1,$2,$3,$4,$5) RETURNING id::text`, userID, sessionHash, purpose, data, expires).Scan(&id)
	return id, err
}

func (s *Postgres) ConsumePasskeyChallenge(ctx context.Context, id, userID, sessionHash, purpose string) ([]byte, error) {
	var data []byte
	err := s.pool.QueryRow(ctx, `UPDATE passkey_challenges SET consumed_at=now() WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND purpose=$4 AND consumed_at IS NULL AND expires_at>now() RETURNING ceremony`, id, userID, sessionHash, purpose).Scan(&data)
	return data, notFound(err)
}

func (s *Postgres) MarkPasskeyStepUp(ctx context.Context, sessionHash, userID string, credentialID []byte) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var activeID []byte
	if err = tx.QueryRow(ctx, `SELECT credential_id FROM passkey_credentials WHERE user_id=$1 AND credential_id=$2 AND revoked_at IS NULL FOR SHARE`, userID, credentialID).Scan(&activeID); err != nil {
		return notFound(err)
	}
	tag, err := tx.Exec(ctx, `UPDATE admin_sessions SET step_up_at=now(),step_up_factor='webauthn_uv' WHERE session_hash=$1 AND user_id=$2 AND expires_at>now()`, sessionHash, userID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO access_security_audits(user_id,event_type,result) VALUES($1,'step_up_success','allowed')`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Postgres) DeleteExpiredPasskeyChallenges(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM passkey_challenges WHERE expires_at<=now()`)
	return err
}

var _ PasskeyStore = (*Postgres)(nil)
