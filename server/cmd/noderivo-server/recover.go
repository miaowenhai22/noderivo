package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miaonex/noderivo/server/internal/store"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

func recoverAdmin(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: noderivo-server reset-admin-password USERNAME")
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return errors.New("interactive terminal required")
	}
	fmt.Fprint(os.Stderr, "New password: ")
	password, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	defer clear(password)
	if err != nil {
		return err
	}
	if len(password) < 8 || len(password) > 72 {
		return errors.New("password must be 8 to 72 bytes")
	}
	fmt.Fprint(os.Stderr, "Confirm password: ")
	confirmation, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	defer clear(confirmation)
	if err != nil {
		return err
	}
	if !bytes.Equal(password, confirmation) {
		return errors.New("passwords differ")
	}
	hash, err := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	url := os.Getenv("NODERIVO_DATABASE_URL")
	if url == "" {
		return errors.New("NODERIVO_DATABASE_URL required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer pool.Close()
	if err = store.NewPostgres(pool).RecoverAdminPassword(ctx, args[0], string(hash)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errors.New("active administrator not found")
		}
		return errors.New("database password reset failed")
	}
	fmt.Println("Password reset. Console sessions and CLI tokens revoked.")
	return nil
}
