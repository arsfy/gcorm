package dbpush

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func requirePGError(t *testing.T, err error, code, constraint string) {
	t.Helper()
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != code || constraint != "" && pg.ConstraintName != constraint {
		t.Fatalf("want %s (%s), got %v", code, constraint, err)
	}
}

func TestPostgresPushPartialUnique(t *testing.T) {
	p := openPostgresPushDB(t)
	const body = `model Sample {
 id BigInt @id @default(autoincrement())
 datasetId BigInt @map("dataset_id")
 slot BigInt?
 kind String @db.Text
 retiredAt DateTime? @map("retired_at") @db.Timestamptz(6)
 total Int @default(1)
 @@unique([datasetId,slot],name:"one_active_sample",where:"kind = 'primary' AND retired_at IS NULL")
 @@unique([datasetId,slot],name:"other",where:"kind = 'other'")
 @@map("sample")
 @@schema("{{b}}_aux")
 }`
	result := p.push(body, false)
	p.requireNoop(body)
	table := p.base + "_aux.sample"
	if !strings.Contains(strings.Join(result.Statements, " "), `CREATE UNIQUE INDEX "one_active_sample"`) {
		t.Fatal(result)
	}
	p.exec("INSERT INTO " + table + ` (dataset_id,slot,kind,retired_at) VALUES (7,42,'primary',now()),(7,42,'primary',now()),(7,42,'secondary',NULL),(7,42,'primary',NULL)`)
	insert := "INSERT INTO " + table + " AS n(dataset_id,slot,kind) VALUES(7,42,'primary')"
	upsert := insert + " ON CONFLICT (dataset_id,slot) WHERE kind='primary' AND retired_at IS NULL DO UPDATE SET total=n.total+1"
	p.check("2", upsert+" RETURNING total")
	_, err := p.db.Exec(insert)
	requirePGError(t, err, "23505", "one_active_sample")
	p.exec("UPDATE " + table + " SET retired_at=now() WHERE kind='primary'")
	p.exec(insert)
	p.check("3", "SELECT count(*) FROM "+table+" WHERE retired_at IS NOT NULL")
	p.exec("INSERT INTO " + table + " (dataset_id,kind) VALUES (7,'primary'),(7,'primary')")
	p.check("2", "SELECT count(*) FROM "+table+" WHERE slot IS NULL")
	p.exec("TRUNCATE " + table)
	errs := make(chan error, 20)
	for range 20 {
		go func() { _, err := p.db.Exec(upsert); errs <- err }()
	}
	for range 20 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	p.check("1:20", "SELECT count(*)||':'||sum(total) FROM "+table)
	changed := strings.Replace(body, "'other'", "'fallback'", 1)
	result = p.push(changed, true)
	if result.ChangeCount != 2 || strings.Contains(strings.Join(result.Statements, " "), "one_active_sample") {
		t.Fatal(result)
	}
	p.requireNoop(changed)
}
