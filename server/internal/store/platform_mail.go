package store

import (
	"context"
	"errors"
	"time"
)

type MailRoute struct {
	ImplicitTLS bool   `json:"implicit_tls,omitempty"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	From        string `json:"from"`
	User        string `json:"user"`
	Secret      string `json:"secret,omitempty"`
}
type PlatformMail struct {
	Revision   int64      `json:"-"`
	Draft      *MailRoute `json:"draft,omitempty"`
	Active     *MailRoute `json:"active,omitempty"`
	Signup     *bool      `json:"signup,omitempty"`
	TestResult string     `json:"test_result,omitempty"`
	TestedAt   *time.Time `json:"tested_at,omitempty"`
}

var ErrMailConflict = errors.New("mail settings changed")

func (s *Postgres) PlatformMail(ctx context.Context) (PlatformMail, error) {
	var m PlatformMail
	var revision int64
	err := s.pool.QueryRow(ctx, "SELECT revision,settings FROM platform_mail_settings WHERE singleton").Scan(&revision, &m)
	m.Revision = revision
	return m, err
}
func (s *Postgres) SavePlatformMail(ctx context.Context, m PlatformMail, actor, action string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, "UPDATE platform_mail_settings SET settings=$1,revision=revision+1 WHERE singleton AND revision=$2", m, m.Revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrMailConflict
	}
	_, err = tx.Exec(ctx, "INSERT INTO platform_mail_audit(revision,actor_id,action) VALUES($1,$2,$3)", m.Revision+1, actor, action)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
