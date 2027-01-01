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
func Deploy(ctx context.Context, db *sql.DB, dialect, migrationDir string) (*DeployResult, error) {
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
	defer session.close()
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

		start := time.Now()
		record := func(q migrationRunner, status string) error {
			recordCtx := ctx
			if dialect == "sqlite" && status == "failed" {
				var cancel context.CancelFunc
				recordCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
			}
			return upsertMigrationRecord(recordCtx, q, dialect, MigrationRecord{
				ID: mig.ID, Checksum: mig.Checksum, ExecutionTimeMs: time.Since(start).Milliseconds(), Status: status, ToolVersion: buildinfo.Version(),
			})
		}
		if dialect == "postgresql" {
			err = applyPostgresScript(ctx, session.pg, mig.UpSQL, func(q migrationRunner) error { return record(q, "applied") })
		} else {
			err = applyMigrationSQL(ctx, db, dialect, mig.UpSQL)
		}
		if err != nil {
			if recordErr := record(session, "failed"); recordErr != nil {
				err = errors.Join(err, fmt.Errorf("record failed migration: %w", recordErr))
			}
			return res, fmt.Errorf("apply migration %q: %w", mig.ID, err)
		}
		if dialect != "postgresql" {
			if err := record(session, "applied"); err != nil {
				return res, fmt.Errorf("record applied migration %q: %w", mig.ID, err)
			}
		}
		res.Applied = append(res.Applied, mig.ID)
	}

	return res, nil
}

// Status compares local migration directories against __gco_migrations in db.
func Status(ctx context.Context, db *sql.DB, dialect, migrationDir string) ([]MigrationStatus, error) {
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
	defer session.close()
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

// Resolve updates __gco_migrations to mark migrationID as "applied" or "rolled_back".
func Resolve(ctx context.Context, db *sql.DB, dialect, migrationDir, migrationID, action string) error {
	if db == nil {
		return fmt.Errorf("migrate resolve: nil database connection")
	}
	if action != "applied" && action != "rolled_back" {
		return fmt.Errorf("unsupported resolve action %q", action)
	}
	var locals []localMigration
	if dialect == "postgresql" {
		var err error
		locals, err = loadLocalMigrations(migrationDir)
		if err != nil {
			return err
		}
	}
	session, err := openMigrationSession(ctx, db, dialect, locals)
	if err != nil {
		return err
	}
	defer session.close()

	checksum := ""
	upPath := filepath.Join(migrationDir, migrationID, "up.sql")
	if data, err := os.ReadFile(upPath); err == nil {
		checksum = checksumString(string(data))
	}

	return upsertMigrationRecord(ctx, session, dialect, MigrationRecord{
		ID:              migrationID,
		Checksum:        checksum,
		ExecutionTimeMs: 0,
		Status:          action,
		ToolVersion:     buildinfo.Version(),
	})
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

func upsertMigrationRecord(ctx context.Context, db migrationRunner, dialect string, rec MigrationRecord) error {
	switch dialect {
	case "postgresql":
		_, err := db.ExecContext(ctx, `INSERT INTO __gco_migrations (id, checksum, execution_time_ms, status, tool_version)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET checksum = EXCLUDED.checksum, applied_at = now(), execution_time_ms = EXCLUDED.execution_time_ms, status = EXCLUDED.status, tool_version = EXCLUDED.tool_version`,
			rec.ID, rec.Checksum, rec.ExecutionTimeMs, rec.Status, rec.ToolVersion)
		return err
	case "mysql":
		_, err := db.ExecContext(ctx, `INSERT INTO __gco_migrations (id, checksum, execution_time_ms, status, tool_version)
VALUES (?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE checksum = VALUES(checksum), applied_at = CURRENT_TIMESTAMP(3), execution_time_ms = VALUES(execution_time_ms), status = VALUES(status), tool_version = VALUES(tool_version)`,
			rec.ID, rec.Checksum, rec.ExecutionTimeMs, rec.Status, rec.ToolVersion)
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
	stmts := splitSQLStatements(script)
	if len(stmts) == 0 {
		return nil
	}

	// SQLite table rebuilds control their transaction and PRAGMAs.
	if scriptManagesOwnTx(stmts) || dialect == "mysql" {
		conn, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		if dialect == "sqlite" {
			return applySQLiteScript(ctx, conn, stmts)
		}
		return execMigrationStatements(ctx, conn, stmts)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := execMigrationStatements(ctx, tx, stmts); err != nil {
		return err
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

func applySQLiteScript(ctx context.Context, conn *sql.Conn, stmts []string) error {
	settings := []sqlitePragma{{name: "foreign_keys"}, {name: "legacy_alter_table"}}
	for i, p := range settings {
		if err := conn.QueryRowContext(ctx, "PRAGMA "+p.name).Scan(&settings[i].value); err != nil {
			return fmt.Errorf("read SQLite %s: %w", p.name, err)
		}
	}
	err := execMigrationStatements(ctx, conn, stmts)
	if err == nil {
		return nil
	}

	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if restoreErr := rollbackSQLiteScript(cleanup, conn, settings); restoreErr != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return errors.Join(err, fmt.Errorf("clean up SQLite migration: %w", restoreErr))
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
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA %s = %d", p.name, p.value)); err != nil {
			return fmt.Errorf("restore %s: %w", p.name, err)
		}
		// SQLite can silently ignore PRAGMA assignments, including
		// foreign_keys changes inside a transaction.
		var got int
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

// splitSQLStatements splits a SQL migration script on top-level semicolons,
// respecting single/double quotes, line/block comments, PostgreSQL dollar-quoted
// bodies ($tag$...$tag$), and SQLite trigger BEGIN ... END blocks.
func splitSQLStatements(script string) []string {
	var stmts []string
	var cur strings.Builder
	beginDepth := 0

	i := 0
	n := len(script)
	for i < n {
		c := script[i]
		// Line comment
		if c == '-' && i+1 < n && script[i+1] == '-' {
			end := strings.IndexByte(script[i:], '\n')
			if end < 0 {
				break
			}
			i += end + 1
			continue
		}
		// Block comment
		if c == '/' && i+1 < n && script[i+1] == '*' {
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				break
			}
			i += end + 4
			continue
		}
		// Single or double quoted string
		if c == '\'' || c == '"' {
			quote := c
			cur.WriteByte(c)
			i++
			for i < n {
				cur.WriteByte(script[i])
				if script[i] == quote {
					if i+1 < n && script[i+1] == quote {
						cur.WriteByte(script[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		// PostgreSQL dollar-quoted string ($tag$...$tag$)
		if c == '$' {
			if tag, ok := parseDollarTag(script[i:]); ok {
				end := strings.Index(script[i+len(tag):], tag)
				if end >= 0 {
					chunk := script[i : i+len(tag)+end+len(tag)]
					cur.WriteString(chunk)
					i += len(chunk)
					continue
				}
			}
		}
		// Track SQLite CREATE TRIGGER ... BEGIN ... END; blocks.
		if isWordStart(script, i) {
			j := i
			for j < n && isWordChar(script[j]) {
				j++
			}
			word := script[i:j]
			upper := strings.ToUpper(word)
			if upper == "BEGIN" && strings.Contains(strings.ToUpper(cur.String()), "CREATE TRIGGER") {
				beginDepth++
			} else if upper == "END" && beginDepth > 0 {
				beginDepth--
			}
			cur.WriteString(word)
			i = j
			continue
		}
		if c == ';' && beginDepth == 0 {
			stmt := strings.TrimSpace(cur.String())
			if stmt != "" {
				stmts = append(stmts, stmt)
			}
			cur.Reset()
			i++
			continue
		}
		cur.WriteByte(c)
		i++
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" {
		stmts = append(stmts, tail)
	}
	return stmts
}

func parseDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		if s[i] == '$' {
			return s[:i+1], true
		}
		if !(s[i] == '_' || (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') || (i > 1 && s[i] >= '0' && s[i] <= '9')) {
			return "", false
		}
	}
	return "", false
}

func isWordStart(s string, i int) bool {
	if !isWordChar(s[i]) {
		return false
	}
	return i == 0 || !isWordChar(s[i-1])
}

func isWordChar(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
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
	if err := db.Ping(); err != nil {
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
