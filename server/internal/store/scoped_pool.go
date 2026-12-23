package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type workspaceContextKey struct{}

// WithWorkspace binds a request to its authenticated personal Workspace.
// Only the HTTP authentication middleware calls this with a User from storage.
func WithWorkspace(ctx context.Context, workspaceID string) context.Context {
	return context.WithValue(ctx, workspaceContextKey{}, workspaceID)
}

type scopedPool struct{ raw *pgxpool.Pool }

func scopeValues(ctx context.Context) (string, string) {
	workspaceID, _ := ctx.Value(workspaceContextKey{}).(string)
	if workspaceID == "" {
		return "", "true"
	}
	return workspaceID, "false"
}

// readOne is for read-only lookups by unique key. SendBatch executes both
// statements in one implicit transaction, so the scope and generic plan mode
// are local to this lookup. Do not use for writes: Scan can fail after commit.
func (p scopedPool) readOne(ctx context.Context, query string, args ...any) pgx.Row {
	workspaceID, system := scopeValues(ctx)
	batch := new(pgx.Batch)
	batch.Queue(`SELECT set_config('noderivo.workspace_id',$1,true),
        set_config('noderivo.system',$2,true),set_config('plan_cache_mode','force_generic_plan',true)`, workspaceID, system)
	batch.Queue(query, args...)
	return batchRow{p.raw.SendBatch(ctx, batch)}
}

type batchRow struct{ results pgx.BatchResults }

func (r batchRow) Scan(dest ...any) error {
	_, err := r.results.Exec()
	if err == nil {
		err = r.results.QueryRow().Scan(dest...)
	}
	closeErr := r.results.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (p scopedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.raw.Begin(ctx)
	if err != nil {
		return nil, err
	}
	workspaceID, system := scopeValues(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('noderivo.workspace_id',$1,true),set_config('noderivo.system',$2,true)`, workspaceID, system); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func (p scopedPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx, err := p.Begin(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(ctx)
		return tag, err
	}
	return tag, tx.Commit(ctx)
}

type scopedRow struct {
	row pgx.Row
	tx  pgx.Tx
	ctx context.Context
}

func (r scopedRow) Scan(dest ...any) error {
	if err := r.row.Scan(dest...); err != nil {
		_ = r.tx.Rollback(r.ctx)
		return err
	}
	return r.tx.Commit(r.ctx)
}

func (p scopedPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx, err := p.Begin(ctx)
	if err != nil {
		return errorRow{err}
	}
	return scopedRow{row: tx.QueryRow(ctx, sql, args...), tx: tx, ctx: ctx}
}

type errorRow struct{ err error }

func (r errorRow) Scan(...any) error { return r.err }

type scopedRows struct {
	pgx.Rows
	tx        pgx.Tx
	ctx       context.Context
	finishErr error
}

func (r *scopedRows) Close() {
	r.Rows.Close()
	if r.tx == nil {
		return
	}
	if r.Rows.Err() != nil {
		r.finishErr = r.tx.Rollback(r.ctx)
	} else {
		r.finishErr = r.tx.Commit(r.ctx)
	}
	r.tx = nil
}
func (r *scopedRows) Err() error {
	if r.tx != nil {
		r.Close()
	}
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.finishErr
}

func (p scopedPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx, err := p.Begin(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return &scopedRows{Rows: rows, tx: tx, ctx: ctx}, nil
}
