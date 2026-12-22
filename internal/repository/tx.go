package repository

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/blockaryan/taskflow/internal/infra"
)

type txCtxKey struct{}

// DBExecutor is satisfied by both *pgxpool.Pool and pgx.Tx so repositories work
// identically inside or outside explicit SQL transactions.
type DBExecutor interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Transactor runs a callback inside a single atomic database transaction.
type Transactor interface {
	WithinTx(ctx context.Context, fn func(txCtx context.Context) error) error
}

// PostgresTransactor implements Transactor using a pgxpool connection pool.
type PostgresTransactor struct {
	db *infra.DB
}

// NewPostgresTransactor constructs a PostgresTransactor.
func NewPostgresTransactor(db *infra.DB) *PostgresTransactor {
	return &PostgresTransactor{db: db}
}

// WithinTx executes fn inside a PostgreSQL transaction, rolling back on error or panic.
func (t *PostgresTransactor) WithinTx(ctx context.Context, fn func(txCtx context.Context) error) error {
	if t == nil || t.db == nil || t.db.Pool == nil {
		return fn(ctx)
	}

	// Support nested calls cleanly by reusing the active transaction if already present.
	if _, ok := txFromContext(ctx); ok {
		return fn(ctx)
	}

	tx, err := t.db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(ctx)
			panic(p)
		}
	}()

	txCtx := context.WithValue(ctx, txCtxKey{}, tx)
	if err := fn(txCtx); err != nil {
		if rbErr := tx.Rollback(ctx); rbErr != nil {
			return fmt.Errorf("tx error: %w (rollback failed: %v)", err, rbErr)
		}
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

func txFromContext(ctx context.Context) (pgx.Tx, bool) {
	tx, ok := ctx.Value(txCtxKey{}).(pgx.Tx)
	return tx, ok && tx != nil
}

func getExecutor(ctx context.Context, pool DBExecutor) DBExecutor {
	if tx, ok := txFromContext(ctx); ok {
		return tx
	}
	return pool
}
