package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/arsfy/gcorm/pkg/tooling/internal/buildinfo"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

// MigrationStatus summarizes the state of a local or database-recorded migration.
type MigrationStatus struct {
	ID              string `json:"id"`
	State           string `json:"state"` // "applied", "pending", "failed", "rolled_back", "checksum_mismatch"
	Checksum        string `json:"checksum"`
	LocalChecksum   string `json:"localChecksum,omitempty"`
	AppliedAt       string `json:"appliedAt,omitempty"`
	ExecutionTimeMs int64  `json:"executionTimeMs,omitempty"`
}

// DeployResult summarizes a migration deployment run.
type DeployResult struct {
	Applied []string
	Skipped []string
}

type localMigration struct {
	ID       string
	Dir      string
	UpSQL    string
	Checksum string
	Manifest MigrationManifest
}

// Deploy applies all pending migrations in migrationDir to db and records each
// migration in __gco_migrations.
func Deploy(ctx context.Context, db *sql.DB, dialect, migrationDir string) (result *DeployResult, err error) {
	if db == nil {
		return nil, fmt.Errorf("migrate deploy: nil database connection")
	}
	locals, err := loadLocalMigrations(migrationDir)
	if err != nil {
		return nil, err
	}
	session, err := openMigrationSession(ctx, db, dialect, locals)
	if err != nil {
		return nil, err
	}
	defer session.finish(&err)
	records, err := loadMigrationRecords(ctx, session)
	if err != nil {
		return nil, err
	}

	// Refuse to proceed if any previously recorded migration is in failed state.
	for _, rec := range records {
		if rec.Status == "failed" {
			return nil, fmt.Errorf("migration %q is in failed state; resolve it with `gco migrate resolve --applied|--rolled-back %s` before deploying", rec.ID, rec.ID)
		}
	}

	res := &DeployResult{}
	for _, mig := range locals {
		if rec, exists := records[mig.ID]; exists {
			if rec.Status == "applied" {
				if rec.Checksum != "" && rec.Checksum != mig.Checksum {
					return res, fmt.Errorf("checksum mismatch for applied migration %q (db=%s, local=%s)", mig.ID, rec.Checksum, mig.Checksum)
				}
				res.Skipped = append(res.Skipped, mig.ID)
				continue
			}
		}

		if err := ctx.Err(); err != nil {
			return res, err
		}
		start := time.Now()
		record := func(q migrationRunner, status string) error {
			recordCtx := ctx
			// Cleanup writes must survive caller cancellation. Atomic writes
			// use the transaction's own context.
			_, atomic := q.(*sql.Tx)
			if !atomic && (dialect == "sqlite" || dialect == "postgresql" && status == "failed") {
				var cancel context.CancelFunc
				recordCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
			}
			return session.record(recordCtx, q, dialect, MigrationRecord{
				ID: mig.ID, Checksum: mig.Checksum, ExecutionTimeMs: time.Since(start).Milliseconds(), Status: status, ToolVersion: buildinfo.Version(),
			})
		}
		switch dialect {
		case "postgresql":
			err = applyPostgresScript(ctx, session.conn, mig.UpSQL, record)
		case "mysql":
			// MySQL DDL commits implicitly and cancellation may destroy the
			// locked connection. Persist a retry barrier before the first SQL.
			session.discard = true
			if err := record(session, "failed"); err != nil {
				return res, fmt.Errorf("mark migration %q incomplete: %w", mig.ID, err)
			}
			if err := applyMySQLScript(ctx, session.conn, mig.UpSQL, session.autocommit); err != nil {
				return res, fmt.Errorf("apply migration %q: %w", mig.ID, err)
			}
		case "sqlite":
			err = runSQLiteMigration(ctx, db, mig.UpSQL, record)
		default:
			err = applyMigrationSQL(ctx, db, dialect, mig.UpSQL)
		}
		if errors.Is(err, errSQLiteCommitted) {
			res.Applied = append(res.Applied, mig.ID)
			return res, fmt.Errorf("migration %q: %w", mig.ID, err)
		}
		if err != nil {
			if recordErr := record(session, "failed"); recordErr != nil {
				err = errors.Join(err, fmt.Errorf("record failed migration: %w", recordErr))
			}
			return res, fmt.Errorf("apply migration %q: %w", mig.ID, err)
		}
		if dialect != "postgresql" && dialect != "sqlite" {
			if err := record(session, "applied"); err != nil {
				return res, fmt.Errorf("record applied migration %q: %w", mig.ID, err)
			}
		}
		res.Applied = append(res.Applied, mig.ID)
	}

	return res, nil
}

// Status compares local migration directories against __gco_migrations in db.
func Status(ctx context.Context, db *sql.DB, dialect, migrationDir string) (result []MigrationStatus, err error) {
	if db == nil {
		return nil, fmt.Errorf("migrate status: nil database connection")
	}
	locals, err := loadLocalMigrations(migrationDir)
	if err != nil {
		return nil, err
	}
	session, err := openMigrationSession(ctx, db, dialect, locals)
	if err != nil {
		return nil, err
	}
	defer session.finish(&err)
	records, err := loadMigrationRecords(ctx, session)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(locals))
	var statuses []MigrationStatus
	for _, mig := range locals {
		seen[mig.ID] = true
		rec, exists := records[mig.ID]
		if !exists {
			statuses = append(statuses, MigrationStatus{
				ID:            mig.ID,
				State:         "pending",
				LocalChecksum: mig.Checksum,
			})
			continue
		}
		state := rec.Status
		if state == "applied" && rec.Checksum != "" && rec.Checksum != mig.Checksum {
			state = "checksum_mismatch"
		}
		statuses = append(statuses, MigrationStatus{
			ID:              mig.ID,
			State:           state,
			Checksum:        rec.Checksum,
			LocalChecksum:   mig.Checksum,
			AppliedAt:       rec.AppliedAt,
			ExecutionTimeMs: rec.ExecutionTimeMs,
		})
	}

	var extraIDs []string
	for id := range records {
		if !seen[id] {
			extraIDs = append(extraIDs, id)
		}
	}
	sort.Strings(extraIDs)
	for _, id := range extraIDs {
		rec := records[id]
		statuses = append(statuses, MigrationStatus{
			ID:              rec.ID,
			State:           rec.Status,
			Checksum:        rec.Checksum,
			AppliedAt:       rec.AppliedAt,
			ExecutionTimeMs: rec.ExecutionTimeMs,
		})
	}

	return statuses, nil
}

func validateMigrationID(id string) error {
	if id == "." || !filepath.IsLocal(id) || strings.ContainsAny(id, "/\\:\x00") {
		return fmt.Errorf("invalid migration ID %q: expected a single directory name", id)
	}
	return nil
}

func readMigrationSQL(dir, id string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.Join(id, "up.sql"))
}

// Resolve updates __gco_migrations to mark migrationID as "applied" or "rolled_back".
func Resolve(ctx context.Context, db *sql.DB, dialect, migrationDir, migrationID, action string) (err error) {
	if db == nil {
		return fmt.Errorf("migrate resolve: nil database connection")
	}
	if err := validateMigrationID(migrationID); err != nil {
		return err
	}
	if action != "applied" && action != "rolled_back" {
		return fmt.Errorf("unsupported resolve action %q", action)
	}
	checksum := ""
	data, err := readMigrationSQL(migrationDir, migrationID)
	if err == nil {
		checksum = checksumString(string(data))
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read up.sql for %q: %w", migrationID, err)
	}
	var locals []localMigration
	if dialect == "postgresql" {
		locals, err = loadLocalMigrations(migrationDir)
		if err != nil {
			return err
		}
	}
	session, err := openMigrationSession(ctx, db, dialect, locals)
	if err != nil {
		return err
	}
	defer session.finish(&err)

	return session.record(ctx, session, dialect, MigrationRecord{
		ID:              migrationID,
		Checksum:        checksum,
		ExecutionTimeMs: 0,
		Status:          action,
		ToolVersion:     buildinfo.Version(),
	})
}

// Ignore unrelated directories, but never hide an incomplete migration.
func checkMissingManifest(dir string) error {
	for _, name := range []string{"up.sql", "down.sql"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return fmt.Errorf("migration %q contains %s but is missing manifest.json", filepath.Base(dir), name)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func loadLocalMigrations(migrationDir string) ([]localMigration, error) {
	entries, err := os.ReadDir(migrationDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var list []localMigration
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(migrationDir, e.Name())
		manifestPath := filepath.Join(dir, "manifest.json")
		mData, err := os.ReadFile(manifestPath)
		if os.IsNotExist(err) {
			if err := checkMissingManifest(dir); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read migration manifest %s: %w", manifestPath, err)
		}
		var manifest MigrationManifest
		if err := json.Unmarshal(mData, &manifest); err != nil {
			return nil, fmt.Errorf("parse manifest %s: %w", manifestPath, err)
		}
		upBytes, err := os.ReadFile(filepath.Join(dir, "up.sql"))
		if err != nil {
			return nil, fmt.Errorf("read up.sql for %s: %w", e.Name(), err)
		}
		upSQL := string(upBytes)
		list = append(list, localMigration{
			ID:       e.Name(),
			Dir:      dir,
			UpSQL:    upSQL,
			Checksum: checksumString(upSQL),
			Manifest: manifest,
		})
	}
	// ReadDir orders by ID, but two generated migrations can have the same
	// second and names sorting opposite to their snapshot dependencies.
	// Only break ties for those generated IDs. Preserve the file order for
	// legacy manifests without timestamps and for custom directory names.
	const prefixLen = len(migrationTimestamp) + 1
	for start := 0; start < len(list); {
		id := list[start].ID
		if len(id) <= prefixLen || id[prefixLen-1] != '_' {
			start++
			continue
		}
		if _, err := time.Parse(migrationTimestamp, id[:prefixLen-1]); err != nil {
			start++
			continue
		}
		end := start + 1
		dated := !list[start].Manifest.CreatedAt.IsZero()
		for end < len(list) && strings.HasPrefix(list[end].ID, id[:prefixLen]) {
			dated = dated && !list[end].Manifest.CreatedAt.IsZero()
			end++
		}
		if dated && end-start > 1 {
			group := list[start:end]
			sort.SliceStable(group, func(i, j int) bool {
				return group[i].Manifest.CreatedAt.Before(group[j].Manifest.CreatedAt)
			})
		}
		start = end
	}
	return list, nil
}

func loadMigrationRecords(ctx context.Context, db migrationRunner) (map[string]MigrationRecord, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, checksum, applied_at, execution_time_ms, status, tool_version FROM __gco_migrations`)
	if err != nil {
		return nil, fmt.Errorf("query __gco_migrations: %w", err)
	}
	defer rows.Close()

	records := make(map[string]MigrationRecord)
	for rows.Next() {
		var rec MigrationRecord
		var appliedAt any
		if err := rows.Scan(&rec.ID, &rec.Checksum, &appliedAt, &rec.ExecutionTimeMs, &rec.Status, &rec.ToolVersion); err != nil {
			return nil, fmt.Errorf("scan __gco_migrations: %w", err)
		}
		switch v := appliedAt.(type) {
		case time.Time:
			rec.AppliedAt = v.UTC().Format(time.RFC3339)
		case []byte:
			rec.AppliedAt = string(v)
		case string:
			rec.AppliedAt = v
		}
		records[rec.ID] = rec
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate __gco_migrations: %w", err)
	}
	return records, nil
}

func (s *migrationSession) record(ctx context.Context, db migrationRunner, dialect string, rec MigrationRecord) error {
	switch dialect {
	case "postgresql":
		_, err := db.ExecContext(ctx, `INSERT INTO __gco_migrations (id, checksum, execution_time_ms, status, tool_version)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET checksum = EXCLUDED.checksum, applied_at = now(), execution_time_ms = EXCLUDED.execution_time_ms, status = EXCLUDED.status, tool_version = EXCLUDED.tool_version`,
			rec.ID, rec.Checksum, rec.ExecutionTimeMs, rec.Status, rec.ToolVersion)
		return err
	case "mysql":
		const query = `INSERT INTO __gco_migrations (id, checksum, execution_time_ms, status, tool_version)
VALUES (?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE checksum = VALUES(checksum), applied_at = CURRENT_TIMESTAMP(3), execution_time_ms = VALUES(execution_time_ms), status = VALUES(status), tool_version = VALUES(tool_version)`
		// Every pending migration records both failed and applied on the
		// locked connection. Reuse one statement for the whole deployment.
		if s.discard && s.history == nil {
			stmt, err := s.conn.PrepareContext(ctx, query)
			if err == nil {
				s.history = stmt
			}
		}
		args := []any{rec.ID, rec.Checksum, rec.ExecutionTimeMs, rec.Status, rec.ToolVersion}
		var err error
		if s.history != nil {
			_, err = s.history.ExecContext(ctx, args...)
		} else {
			// Resolve is a single write. Also support drivers configured
			// for client-side interpolation without prepared statements.
			_, err = db.ExecContext(ctx, query, args...)
		}
		if err == nil && !s.autocommit {
			// Persist history without changing the script's transaction mode.
			_, err = s.conn.ExecContext(ctx, "COMMIT AND NO CHAIN NO RELEASE")
		}
		return err
	default: // sqlite
		_, err := db.ExecContext(ctx, `INSERT INTO __gco_migrations (id, checksum, execution_time_ms, status, tool_version)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET checksum = excluded.checksum, applied_at = datetime('now'), execution_time_ms = excluded.execution_time_ms, status = excluded.status, tool_version = excluded.tool_version`,
			rec.ID, rec.Checksum, rec.ExecutionTimeMs, rec.Status, rec.ToolVersion)
		return err
	}
}

func applyMigrationSQL(ctx context.Context, db *sql.DB, dialect, script string) error {
	if dialect == "postgresql" {
		conn, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return applyPostgresScript(ctx, conn, script, nil)
	}
	if dialect == "mysql" {
		conn, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		defer conn.Raw(func(any) error { return driver.ErrBadConn })
		var autocommit bool
		if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.autocommit").Scan(&autocommit); err != nil {
			return err
		}
		return applyMySQLScript(ctx, conn, script, autocommit)
	}
	return runSQLiteMigration(ctx, db, script, nil)
}

func runSQLiteMigration(ctx context.Context, db *sql.DB, script string, record func(migrationRunner, string) error) error {
	stmts := splitSQLStatements(script, "sqlite")
	// A script may commit before history can be written. A durable failure
	// marker prevents replay if the process dies or the final write fails.
	if scriptManagesOwnTx(stmts) {
		conn, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return applySQLiteScript(ctx, conn, stmts, record)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := execMigrationStatements(ctx, tx, stmts); err != nil {
		return err
	}
	if record != nil {
		if err := record(tx, "applied"); err != nil {
			return fmt.Errorf("record SQLite migration: %w", err)
		}
	}
	return tx.Commit()
}

func execMigrationStatements(ctx context.Context, q migrationRunner, stmts []string) error {
	for _, stmt := range stmts {
		if _, err := q.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec %q: %w", truncateSQL(stmt), err)
		}
	}
	return nil
}

type sqlitePragma struct {
	name  string
	value int
}

// sqliteHistoryCommit returns the COMMIT that can atomically record this
// script, or -1 if there may be other commits or writes outside the transaction.
func sqliteHistoryCommit(stmts []string) int {
	start, commit := 0, len(stmts)-1
	// Allow the connection-local settings surrounding sqliteRebuildScript.
	if len(stmts) >= 6 && stmts[0] == "PRAGMA foreign_keys = OFF" &&
		stmts[2] == "PRAGMA legacy_alter_table = ON" &&
		stmts[commit-1] == "PRAGMA legacy_alter_table = OFF" && stmts[commit] == "PRAGMA foreign_keys = ON" {
		start, commit = 1, commit-2
	}
	if start >= commit || !strings.EqualFold(stmts[commit], "COMMIT") {
		return -1
	}
	switch strings.ToUpper(stmts[start]) {
	case "BEGIN", "BEGIN TRANSACTION", "BEGIN IMMEDIATE", "BEGIN DEFERRED", "BEGIN EXCLUSIVE":
	default:
		return -1
	}
	for _, stmt := range stmts[start+1 : commit] {
		if stmt == "PRAGMA legacy_alter_table = ON" {
			continue
		}
		word, _, _ := strings.Cut(stmt, " ")
		switch strings.ToUpper(word) {
		case "CREATE", "ALTER", "DROP", "INSERT", "UPDATE", "DELETE", "REPLACE", "SELECT":
		default:
			return -1
		}
	}
	return commit
}

var errSQLiteCommitted = errors.New("SQLite migration committed but session cleanup failed")

func applySQLiteScript(ctx context.Context, conn *sql.Conn, stmts []string, record func(migrationRunner, string) error) error {
	commit := sqliteHistoryCommit(stmts)
	if record != nil && commit < 0 {
		if err := record(conn, "failed"); err != nil {
			return fmt.Errorf("mark SQLite migration incomplete: %w", err)
		}
	}
	settings := []sqlitePragma{{name: "foreign_keys"}, {name: "legacy_alter_table"}}
	for i, p := range settings {
		if err := conn.QueryRowContext(ctx, "PRAGMA "+p.name).Scan(&settings[i].value); err != nil {
			return fmt.Errorf("read SQLite %s: %w", p.name, err)
		}
	}
	var err error
	committed := false
	if commit >= 0 {
		if stmts[0] == "PRAGMA foreign_keys = OFF" {
			err = execSQLiteRebuild(ctx, conn, stmts[:commit])
		} else {
			err = execMigrationStatements(ctx, conn, stmts[:commit])
		}
		if err == nil && record != nil {
			err = record(conn, "applied")
		}
		if err == nil {
			err = execMigrationStatements(ctx, conn, stmts[commit:commit+1])
			committed = err == nil
		}
		stmts = stmts[commit+1:]
	}
	if err == nil {
		err = execMigrationStatements(ctx, conn, stmts)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err == nil {
		// SQLite rejects nested BEGIN. Roll back either this empty probe
		// or the unfinished script before returning the connection.
		if _, probeErr := conn.ExecContext(cleanup, "BEGIN"); probeErr != nil {
			err = fmt.Errorf("verify SQLite migration ended its transaction: %w", probeErr)
		}
	}
	restoreErr := rollbackSQLiteScript(cleanup, conn, settings)
	if restoreErr != nil {
		err = errors.Join(err, fmt.Errorf("clean up SQLite migration: %w", restoreErr))
	}
	if restoreErr != nil || (committed && err != nil) {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	if committed && err != nil {
		return errors.Join(errSQLiteCommitted, err)
	}
	if err == nil && record != nil && commit < 0 {
		return record(conn, "applied")
	}
	return err
}

func rollbackSQLiteScript(ctx context.Context, conn *sql.Conn, settings []sqlitePragma) error {
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		// BEGIN may have failed, or INSERT OR ROLLBACK may have already
		// ended the transaction. Verify that a fresh transaction can run
		// before discarding a potentially in-memory database.
		if _, probeErr := conn.ExecContext(ctx, "BEGIN"); probeErr != nil {
			return fmt.Errorf("rollback: %w", err)
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			return fmt.Errorf("rollback probe: %w", err)
		}
	}
	for _, p := range settings {
		// Rebuild scripts normally restore both settings themselves.
		var got int
		if err := conn.QueryRowContext(ctx, "PRAGMA "+p.name).Scan(&got); err != nil {
			return fmt.Errorf("read %s: %w", p.name, err)
		}
		if got == p.value {
			continue
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA %s = %d", p.name, p.value)); err != nil {
			return fmt.Errorf("restore %s: %w", p.name, err)
		}
		// SQLite can silently ignore PRAGMA assignments, including
		// foreign_keys changes inside a transaction.
		if err := conn.QueryRowContext(ctx, "PRAGMA "+p.name).Scan(&got); err != nil {
			return fmt.Errorf("verify %s: %w", p.name, err)
		}
		if got != p.value {
			return fmt.Errorf("restore %s: got %d, want %d", p.name, got, p.value)
		}
	}
	return nil
}

func scriptManagesOwnTx(stmts []string) bool {
	for _, s := range stmts {
		upper := strings.ToUpper(strings.TrimSpace(s))
		if strings.HasPrefix(upper, "BEGIN") || strings.HasPrefix(upper, "PRAGMA FOREIGN_KEYS") {
			return true
		}
	}
	return false
}

func truncateSQL(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

func normalizeMySQLMigrateURL(raw string) (string, error) {
	return schemautil.MySQLDSN(raw)
}

func openMigrateDB(provider, connURL string) (*sql.DB, string, error) {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" {
		switch {
		case strings.HasPrefix(connURL, "postgres://"), strings.HasPrefix(connURL, "postgresql://"):
			p = "postgresql"
		case schemautil.IsMySQLDSN(connURL):
			p = "mysql"
		case strings.HasPrefix(connURL, "file:"), strings.HasPrefix(connURL, "sqlite:"):
			p = "sqlite"
		default:
			p = "sqlite"
		}
	}
	var driverName string
	dsn := connURL
	switch p {
	case "postgresql", "postgres":
		p = "postgresql"
		driverName = "pgx"
		if strings.HasPrefix(connURL, "postgres://") || strings.HasPrefix(connURL, "postgresql://") {
			parsed, err := schemautil.PostgresURL(connURL)
			if err != nil {
				return nil, "", err
			}
			dsn = parsed.String()
		}
	case "mysql":
		driverName = "mysql"
		normalized, err := normalizeMySQLMigrateURL(dsn)
		if err != nil {
			return nil, "", err
		}
		dsn = normalized
	case "sqlite":
		driverName = "sqlite"
		dsn = strings.TrimPrefix(dsn, "sqlite://")
	default:
		return nil, "", fmt.Errorf("unsupported provider %q", provider)
	}
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, "", fmt.Errorf("invalid %s connection configuration", p)
	}
	if p == "sqlite" {
		_, err = sqliteDatabasePath(context.Background(), db)
	} else {
		err = db.Ping()
	}
	if err != nil {
		_ = db.Close()
		return nil, "", err
	}
	return db, p, nil
}

// resolveMigrateConnection resolves a URL and provider from explicit flags,
// schema datasource, or config. Returns ok=false when no database URL is configured.
func resolveMigrateConnection(explicitURL, explicitProvider, schemaPath, configPath string) (string, string, bool, error) {
	if explicitURL != "" {
		return explicitURL, explicitProvider, true, nil
	}
	loaded, err := schemautil.LoadFromConfig(schemaPath, configPath)
	if err != nil && (schemaPath != "" || configPath != "") {
		return "", "", false, err
	}
	if err != nil || loaded == nil || loaded.Schema == nil || loaded.Schema.Datasource == nil {
		return "", "", false, nil
	}
	ds := loaded.Schema.Datasource
	provider := explicitProvider
	if provider == "" {
		provider = ds.Provider
	}
	if ds.EnvVar != "" {
		if v := os.Getenv(ds.EnvVar); v != "" {
			return v, provider, true, nil
		}
		return "", provider, false, nil
	}
	if ds.URL != "" {
		return ds.URL, provider, true, nil
	}
	return "", provider, false, nil
}
