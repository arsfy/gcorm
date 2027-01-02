// Package mysqllock serializes schema changes across db push and migrate deploy.
package mysqllock

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

// Named locks are server-wide and limited to 64 characters. Match the
// server's database name case rules and retain the acquired name across USE.
func Acquire(ctx context.Context, conn *sql.Conn) (string, error) {
	const query = `SELECT lock_name, IF(lock_name IS NULL, 0, GET_LOCK(lock_name, 60)) FROM (
		SELECT CONCAT('gco_dbpush_', LEFT(SHA2(
			IF(@@lower_case_table_names = 0, DATABASE(), LOWER(DATABASE())), 256), 32)) AS lock_name
	) AS target`
	var name sql.NullString
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, query).Scan(&name, &got); err != nil {
		// An interrupted query can lose the response after the server took the lock.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return "", err
	}
	if !name.Valid {
		return "", fmt.Errorf("no default MySQL database selected")
	}
	if !got.Valid {
		return "", fmt.Errorf("GET_LOCK returned NULL")
	}
	if got.Int64 != 1 {
		return "", fmt.Errorf("timed out")
	}
	return name.String, nil
}

func Release(ctx context.Context, conn *sql.Conn, name string) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	var released sql.NullInt64
	err := conn.QueryRowContext(cleanup, `SELECT RELEASE_LOCK(?)`, name).Scan(&released)
	if err == nil && released.Valid && released.Int64 == 1 {
		return nil
	}

	// Named locks belong to the session. Only return it to the pool after
	// MySQL has confirmed the release.
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	if err != nil {
		return fmt.Errorf("RELEASE_LOCK: %w", err)
	}
	return fmt.Errorf("session did not own %s", name)
}
