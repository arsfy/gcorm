package dbpush

import (
	"bytes"
	"testing"

	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
	"github.com/arsfy/gcorm/testdata/inbox"
)

// Measure the compiler and planner separately from database round trips.
func BenchmarkInbox(b *testing.B) {
	files := inbox.Project(b, "bench")
	compile := func() *schemautil.LoadedSchema {
		result, err := schemautil.LoadFS(files, "")
		if err != nil {
			b.Fatal(err)
		}
		return result
	}
	first, second := compile(), compile()
	b.Run("CompileMapFS", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			compile()
		}
	})
	b.Run("DiffUnchanged", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			cs := migrate.Diff(first.Schema, second.Schema)
			if cs.Err != nil || len(cs.Changes) > 0 || cs.OwnershipChanged || cs.SeedsChanged {
				b.Fatal(cs)
			}
		}
	})
	b.Run("InitialDDL", func(b *testing.B) {
		b.ReportAllocs()
		gen := migrate.DDLGenerator{Schema: first.Schema, Dialect: "postgresql"}
		for b.Loop() {
			cs := migrate.Diff(nil, first.Schema)
			if len(gen.GenerateUp(cs)) == 0 {
				b.Fatal(cs.Err)
			}
		}
	})
}

// BenchmarkPostgresInboxPush uses one warm connection pool and isolated,
// already provisioned schemas per run. All cases include source compilation.
func BenchmarkPostgresInboxPush(b *testing.B) {
	p := openPostgresPushDB(b)
	opts := Options{SchemaFS: inbox.Project(b, p.base), DatabaseURL: p.dsn}
	if _, err := Push(b.Context(), p.db, opts); err != nil {
		b.Fatal(err)
	}
	p.exec("CREATE INDEX by_total ON " + p.base + "_inbox.notification(total)")
	noSeed := inbox.Project(b, p.base)
	sql := noSeed["sql.gcorm"]
	sql.Data, _, _ = bytes.Cut(sql.Data, []byte("seed InboxClock"))
	for _, tc := range []struct {
		name      string
		dry, seed bool
	}{
		{"DryRun", true, true}, {"NoSeed", false, false}, {"Idempotent", false, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			run := opts
			run.DryRun = tc.dry
			if !tc.seed {
				run.SchemaFS = noSeed
			}
			for b.Loop() {
				r, err := Push(b.Context(), p.db, run)
				if err != nil || !r.Noop || (len(r.AppliedSeeds) == 1) != (tc.seed && !tc.dry) {
					b.Fatal(r, err)
				}
			}
		})
	}
}
