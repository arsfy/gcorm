package runtime

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Executor is the minimal database execution interface.
// Both DB and Tx implement this interface.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Logger defines the interface for structured logging within the ORM.
type Logger interface {
	Log(ctx context.Context, level LogLevel, msg string, args ...any)
}

// LogLevel represents the severity of a log message.
type LogLevel int

const (
	LogLevelDebug LogLevel = iota
	LogLevelInfo
	LogLevelWarn
	LogLevelError
)

// DB wraps a database connection with ORM-specific functionality.
type DB struct {
	executor Executor
	dialect  Dialect
	logger   Logger
	rawDB    *sql.DB
}

// NewDB creates a new DB instance from a *sql.DB connection.
func NewDB(rawDB *sql.DB, dialect Dialect, opts ...Option) *DB {
	db := &DB{
		executor: rawDB,
		dialect:  dialect,
		rawDB:    rawDB,
	}
	for _, opt := range opts {
		opt(db)
	}
	return db
}

// Option configures a DB instance.
type Option func(*DB)

// WithLogger sets the logger for the DB.
func WithLogger(l Logger) Option {
	return func(db *DB) {
		db.logger = l
	}
}

// Logger returns the configured logger, if any.
func (db *DB) Logger() Logger {
	return db.logger
}

// Close closes the underlying database connection.
func (db *DB) Close() error {
	if db.rawDB == nil {
		return nil
	}
	return db.rawDB.Close()
}

func logExec(ctx context.Context, l Logger, op, query string, dur time.Duration, err error) {
	if err != nil {
		l.Log(ctx, LogLevelError, op, "query", query, "duration", dur, "error", err)
		return
	}
	l.Log(ctx, LogLevelDebug, op, "query", query, "duration", dur)
}

func logTxAction(ctx context.Context, l Logger, action string, dur time.Duration, err error) {
	if err != nil {
		l.Log(ctx, LogLevelError, "tx."+action, "action", action, "duration", dur, "error", err)
		return
	}
	l.Log(ctx, LogLevelDebug, "tx."+action, "action", action, "duration", dur)
}

// ExecContext executes a query without returning rows.
func (db *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if db.logger == nil {
		return db.executor.ExecContext(ctx, query, args...)
	}
	start := time.Now()
	res, err := db.executor.ExecContext(ctx, query, args...)
	logExec(ctx, db.logger, "db.exec", query, time.Since(start), err)
	return res, err
}

// QueryContext executes a query that returns rows.
func (db *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if db.logger == nil {
		return db.executor.QueryContext(ctx, query, args...)
	}
	start := time.Now()
	rows, err := db.executor.QueryContext(ctx, query, args...)
	logExec(ctx, db.logger, "db.query", query, time.Since(start), err)
	return rows, err
}

// QueryRowContext executes a query expected to return at most one row.
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if db.logger == nil {
		return db.executor.QueryRowContext(ctx, query, args...)
	}
	start := time.Now()
	row := db.executor.QueryRowContext(ctx, query, args...)
	logExec(ctx, db.logger, "db.query_row", query, time.Since(start), nil)
	return row
}

// Executor returns the underlying executor.
func (db *DB) Executor() Executor {
	return db.executor
}

// Dialect returns the database dialect.
func (db *DB) Dialect() Dialect {
	return db.dialect
}

// RawDB returns the underlying *sql.DB.
func (db *DB) RawDB() *sql.DB {
	return db.rawDB
}

// Tx executes a function within a database transaction.
// If the function returns an error, the transaction is rolled back.
// Otherwise, the transaction is committed, unless the function already
// completed the transaction itself via tx.Commit or tx.Rollback.
func (db *DB) Tx(ctx context.Context, fn func(tx *Tx) error) error {
	return db.TxWithOptions(ctx, nil, fn)
}

// TxWithOptions executes a function within a transaction with specific options.
// If fn returns an error, the transaction is rolled back (unless fn already
// completed it) and the error is returned. If fn panics or calls runtime.Goexit,
// the transaction is rolled back (unless fn already completed it) and any panic
// is re-raised. If fn completes the transaction itself via tx.Commit or
// tx.Rollback and returns nil, TxWithOptions reports success without committing
// again.
func (db *DB) TxWithOptions(ctx context.Context, opts *sql.TxOptions, fn func(tx *Tx) error) error {
	if db.rawDB == nil {
		return errors.New("gco: nil database connection")
	}
	start := time.Now()
	rawTx, err := db.rawDB.BeginTx(ctx, opts)
	if db.logger != nil {
		logTxAction(ctx, db.logger, "begin", time.Since(start), err)
	}
	if err != nil {
		return err
	}

	tx := &Tx{
		executor: rawTx,
		rawTx:    rawTx,
		dialect:  db.dialect,
		logger:   db.logger,
	}

	completed := false
	defer func() {
		if !completed && !tx.done.Load() {
			_ = tx.Rollback()
		}
		if p := recover(); p != nil {
			panic(p)
		}
	}()

	if err := fn(tx); err != nil {
		completed = true
		if !tx.done.Load() {
			if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && tx.logger != nil {
				logTxAction(ctx, tx.logger, "rollback", 0, rbErr)
			}
		}
		return err
	}

	completed = true
	if tx.done.Load() {
		// fn already committed or rolled back the transaction itself.
		return nil
	}
	return tx.Commit()
}

var _ Executor = (*DB)(nil)
