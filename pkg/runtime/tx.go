package runtime

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Tx wraps a database transaction with ORM-specific functionality.
type Tx struct {
	executor Executor
	rawTx    *sql.Tx
	dialect  Dialect
	logger   Logger
	mu       sync.Mutex
	done     atomic.Bool
}

// Executor returns the transaction executor.
func (tx *Tx) Executor() Executor {
	return tx.executor
}

// Dialect returns the database dialect.
func (tx *Tx) Dialect() Dialect {
	return tx.dialect
}

// Logger returns the configured logger, if any.
func (tx *Tx) Logger() Logger {
	return tx.logger
}

// ExecContext executes a query within the transaction without returning rows.
func (tx *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if tx.logger == nil {
		return tx.executor.ExecContext(ctx, query, args...)
	}
	start := time.Now()
	res, err := tx.executor.ExecContext(ctx, query, args...)
	logExec(ctx, tx.logger, "tx.exec", query, time.Since(start), err)
	return res, err
}

// QueryContext executes a query within the transaction that returns rows.
func (tx *Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if tx.logger == nil {
		return tx.executor.QueryContext(ctx, query, args...)
	}
	start := time.Now()
	rows, err := tx.executor.QueryContext(ctx, query, args...)
	logExec(ctx, tx.logger, "tx.query", query, time.Since(start), err)
	return rows, err
}

// QueryRowContext executes a query within the transaction expected to return at most one row.
func (tx *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if tx.logger == nil {
		return tx.executor.QueryRowContext(ctx, query, args...)
	}
	start := time.Now()
	row := tx.executor.QueryRowContext(ctx, query, args...)
	logExec(ctx, tx.logger, "tx.query_row", query, time.Since(start), nil)
	return row
}

// Commit commits the transaction.
func (tx *Tx) Commit() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.done.Load() {
		return errors.New("gco: transaction already completed")
	}
	start := time.Now()
	err := tx.rawTx.Commit()
	if err == nil || errors.Is(err, sql.ErrTxDone) {
		tx.done.Store(true)
	}
	if tx.logger != nil {
		logTxAction(context.Background(), tx.logger, "commit", time.Since(start), err)
	}
	return err
}

// Rollback rolls back the transaction.
func (tx *Tx) Rollback() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.done.Load() {
		return errors.New("gco: transaction already completed")
	}
	start := time.Now()
	err := tx.rawTx.Rollback()
	tx.done.Store(true)
	if tx.logger != nil {
		logTxAction(context.Background(), tx.logger, "rollback", time.Since(start), err)
	}
	return err
}

var _ Executor = (*Tx)(nil)
