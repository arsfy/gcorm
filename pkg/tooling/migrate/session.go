package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/flock"

	"github.com/arsfy/gcorm/pkg/tooling/internal/mysqllock"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

type migrationRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type migrationSession struct {
	migrationRunner
	conn       *sql.Conn
	discard    bool
	autocommit bool
	history    *sql.Stmt
	close      func() error
}

// Lock before creating or reading history. PostgreSQL and MySQL hold their
// locks on the same connection that executes the migration.
func openMigrationSession(ctx context.Context, db *sql.DB, dialect string, locals []localMigration) (*migrationSession, error) {
	for _, m := range locals {
		if provider := schemaProvider(m.Manifest.SchemaSnapshot); provider != "" && provider != dialect {
			return nil, fmt.Errorf("migration %s targets %s, connection uses %s", m.ID, provider, dialect)
		}
	}
	s := &migrationSession{migrationRunner: db, close: func() error { return nil }}
	switch dialect {
	case "postgresql":
		var ns string
		for i, m := range locals {
			name := schemautil.PostgresNamespace(m.Manifest.SchemaSnapshot)
			// An implicit namespace uses the connection's search_path and
			// cannot safely be replaced with a later explicit namespace.
			if i > 0 && ns != name {
				return nil, fmt.Errorf("migration %s changes the default PostgreSQL schema from %q to %q; move migration history explicitly", m.ID, ns, name)
			}
			ns = name
		}
		conn, release, err := lockDeployment(ctx, db, ns)
		if err != nil {
			return nil, err
		}
		s.migrationRunner, s.conn = conn, conn
		s.close = func() error {
			release()
			return nil
		}
	case "mysql":
		conn, err := db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		lockName, err := mysqllock.Acquire(ctx, conn)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("lock MySQL deployment: %w", err)
		}
		s.migrationRunner, s.conn = conn, conn
		s.close = func() error {
			defer conn.Close()
			if s.discard {
				// A script can change arbitrary session variables, not just
				// foreign_key_checks. Never pool a script execution session.
				defer conn.Raw(func(any) error { return driver.ErrBadConn })
			}
			// A history SELECT alone can start a transaction with autocommit off.
			if s.discard || !s.autocommit {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				if _, err := conn.ExecContext(cleanup, "ROLLBACK AND NO CHAIN NO RELEASE"); err != nil {
					_ = conn.Raw(func(any) error { return driver.ErrBadConn })
					return fmt.Errorf("rollback MySQL session: %w", err)
				}
			}
			return mysqllock.Release(ctx, conn, lockName)
		}
		if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.autocommit").Scan(&s.autocommit); err != nil {
			s.discard = true
			return nil, errors.Join(fmt.Errorf("read MySQL autocommit: %w", err), s.close())
		}
	case "sqlite":
		release, err := lockSQLiteDeployment(ctx, db)
		if err != nil {
			return nil, fmt.Errorf("lock SQLite deployment: %w", err)
		}
		s.close = release
	}
	if _, err := s.ExecContext(ctx, CreateMigrationsTable(dialect)); err != nil {
		return nil, errors.Join(fmt.Errorf("ensure __gco_migrations table: %w", err), s.close())
	}
	return s, nil
}

func (s *migrationSession) finish(err *error) {
	if s.history != nil {
		s.history.Close()
	}
	if releaseErr := s.close(); releaseErr != nil {
		*err = errors.Join(*err, fmt.Errorf("unlock migration session: %w", releaseErr))
	}
}

// Shared in-memory databases have no filename and cannot span processes.
var sqliteMemoryLock = make(chan struct{}, 1)

// The PRAGMA itself reports main first without reading the schema. SELECT
// (including a driver Ping or a query on pragma_database_list) can return
// SQLITE_BUSY while the preceding deployment holds an exclusive transaction.
func sqliteDatabasePath(ctx context.Context, db *sql.DB) (string, error) {
	var seq int
	var name, path string
	if err := db.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		return "", err
	}
	if name != "main" {
		return "", fmt.Errorf("expected main SQLite database, got %q", name)
	}
	return path, nil
}

func lockSQLiteDeployment(ctx context.Context, db *sql.DB) (func() error, error) {
	path, err := sqliteDatabasePath(ctx, db)
	if err != nil {
		return nil, err
	}
	if path == "" {
		select {
		case sqliteMemoryLock <- struct{}{}:
			return func() error {
				<-sqliteMemoryLock
				return nil
			}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// A rebuild commits its own transaction. Keep a separate OS lock across
	// all commits and history writes. Never unlink a file with possible waiters.
	lock := flock.New(path + ".gcorm-migrate.lock")
	if _, err := lock.TryLockContext(ctx, 25*time.Millisecond); err != nil {
		return nil, err
	}
	return lock.Close, nil
}
