// Package mysqllock serializes schema changes across db push and migrate deploy.
package mysqllock

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

func Acquire(ctx context.Context, conn *sql.Conn) error {
	var got int
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK('gco_dbpush', 60)`).Scan(&got); err != nil {
		// An interrupted query can lose the response after the server took the lock.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	if got != 1 {
		return fmt.Errorf("timed out")
	}
	return nil
}

func Release(ctx context.Context, conn *sql.Conn) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	var released sql.NullInt64
	err := conn.QueryRowContext(cleanup, `SELECT RELEASE_LOCK('gco_dbpush')`).Scan(&released)
	if err == nil && released.Valid && released.Int64 == 1 {
		return nil
	}

	// Named locks belong to the session. Only return it to the pool after
	// MySQL has confirmed the release.
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	if err != nil {
		return fmt.Errorf("RELEASE_LOCK: %w", err)
	}
	return fmt.Errorf("session did not own gco_dbpush")
}
