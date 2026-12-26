package dbpush

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

// SeedAction deliberately omits the SQL and data values.
type SeedAction struct {
	ID       string
	Mode     string
	Checksum string
}

// planSeeds never creates a table. Even a schema-only preview needs the real
// ledger when the schema contains Once declarations.
func planSeeds(ctx context.Context, q sqlRunner, schema *ir.Schema, ns string, result *Result) ([]*ir.Seed, error) {
	var once []string
	for _, s := range schema.Seeds {
		if s.Mode == "Once" {
			once = append(once, s.Name)
		}
	}
	applied := map[string]string{}
	if len(once) > 0 {
		if q == nil {
			return nil, fmt.Errorf("Once seeds require a database to check history")
		}
		table := quotePostgresIdent(ns) + "." + migrate.SeedTable
		var exists bool
		if err := q.QueryRowContext(ctx, "SELECT pg_catalog.to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil {
			return nil, fmt.Errorf("check seed history: %w", err)
		}
		if exists {
			rows, err := q.QueryContext(ctx, "SELECT id,checksum FROM "+table+" WHERE id=ANY($1::text[])", postgresTextArray(once))
			if err != nil {
				return nil, fmt.Errorf("read seed history: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var name, checksum string
				if err := rows.Scan(&name, &checksum); err != nil {
					return nil, err
				}
				applied[name] = checksum
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
	}
	var pending []*ir.Seed
	for _, s := range schema.Seeds {
		if hash, ok := applied[s.Name]; ok {
			if hash != s.Checksum {
				return nil, fmt.Errorf("Once seed %s checksum changed; choose a new logical ID", s.Name)
			}
			continue
		}
		result.PlannedSeeds = append(result.PlannedSeeds, SeedAction{ID: s.Name, Mode: s.Mode, Checksum: s.Checksum})
		pending = append(pending, s)
	}
	return pending, nil
}

func applySeeds(ctx context.Context, tx *sql.Tx, gen migrate.DDLGenerator, seeds []*ir.Seed) error {
	for _, step := range gen.SeedSteps(seeds) {
		if _, err := tx.ExecContext(ctx, step.SQL); err != nil {
			return fmt.Errorf("apply initialization data: %w", err)
		}
	}
	return nil
}
