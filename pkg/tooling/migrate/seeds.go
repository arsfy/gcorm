package migrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

const (
	SeedTable        = sqlname.SeedTable
	PostgresPushLock = "SELECT pg_catalog.pg_advisory_xact_lock(2824262875)"
)

func compareSeeds(cs *Changeset, old, target *ir.Schema) {
	if len(old.Seeds)+len(target.Seeds) == 0 {
		return
	}
	byName := map[string]*ir.Seed{}
	for _, s := range old.Seeds {
		byName[s.Name] = s
	}
	cs.SeedsChanged = len(old.Seeds) != len(target.Seeds)
	for _, s := range target.Seeds {
		prev := byName[s.Name]
		if prev != nil && prev.Mode == s.Mode && prev.Checksum == s.Checksum {
			if prev.Source != s.Source || !slices.Equal(prev.DependsOn, s.DependsOn) {
				cs.SeedsChanged = true
			}
			continue
		}
		if prev != nil && prev.Mode == "Once" && s.Mode == "Once" {
			cs.Err = fmt.Errorf("Once seed %s checksum changed; choose a new logical ID", s.Name)
			return
		}
		if len(s.Statements) == 0 {
			cs.Err = fmt.Errorf("seed %s has no executable DML; compile the source before generating a migration", s.Name)
			return
		}
		cs.SeedsChanged = true
		cs.Seeds = append(cs.Seeds, s)
	}
}

// SeedSteps produces DML for an already locked transaction. A DO block contains the
// Once claim and DML, keeping both atomic even for statement-based callers.
// PostgreSQL executes each DML statement separately, never inside a string
// concatenated with transaction control or other author-provided statements.
func (g DDLGenerator) SeedSteps(seeds []*ir.Seed) []DDLStep {
	if len(seeds) == 0 {
		return nil
	}
	table := g.metadataTable(SeedTable)
	steps := make([]DDLStep, 0, len(seeds)+1)
	created := false
	for _, s := range seeds {
		if s.Mode == "Once" && !created {
			steps = append(steps, DDLStep{SQL: "CREATE TABLE IF NOT EXISTS " + table + " (id text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now());", SingleStatement: true})
			created = true
		}
		var b strings.Builder
		b.WriteString("BEGIN\n")
		if s.Mode == "Once" {
			fmt.Fprintf(&b, "  INSERT INTO %s (id, checksum) VALUES (%s, %s) ON CONFLICT (id) DO NOTHING;\n", table, quoteSQLString(s.Name), quoteSQLString(s.Checksum))
			fmt.Fprintf(&b, "  IF NOT FOUND THEN\n    IF NOT EXISTS (SELECT 1 FROM %s WHERE id=%s AND checksum=%s) THEN\n      RAISE EXCEPTION 'Once seed %% checksum changed; choose a new logical ID', %s;\n    END IF;\n    RETURN;\n  END IF;\n", table, quoteSQLString(s.Name), quoteSQLString(s.Checksum), quoteSQLString(s.Name))
		}
		b.WriteString("  BEGIN\n")
		for _, stmt := range s.Statements {
			fmt.Fprintf(&b, "    EXECUTE %s;\n", dollarQuoted(stmt))
		}
		fmt.Fprintf(&b, "  EXCEPTION WHEN OTHERS THEN\n    RAISE EXCEPTION 'seed %% failed (SQLSTATE %%)', %s, SQLSTATE USING ERRCODE=SQLSTATE;\n  END;\nEND;", quoteSQLString(s.Name))
		steps = append(steps, DDLStep{SQL: "DO " + dollarQuoted(b.String()) + ";", SingleStatement: true})
	}
	return steps
}
