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
	const body = `model Notice {
 id BigInt @id @default(autoincrement())
 uid BigInt
 bid BigInt?
 kind String @db.Text
 readAt DateTime? @map("read_at") @db.Timestamptz(6)
 total Int @default(1)
 @@unique([uid,bid],name:"one_open_book",where:"kind = 'comic_update' AND read_at IS NULL")
 @@unique([uid,bid],name:"other",where:"kind = 'other'")
 @@map("notification")
 @@schema("{{b}}_inbox")
 }`
	result := p.push(body, false)
	p.requireNoop(body)
	table := p.base + "_inbox.notification"
	if !strings.Contains(strings.Join(result.Statements, " "), `CREATE UNIQUE INDEX "one_open_book"`) {
		t.Fatal(result)
	}
	p.exec("INSERT INTO " + table + ` (uid,bid,kind,read_at) VALUES (7,42,'comic_update',now()),(7,42,'comic_update',now()),(7,42,'post_reply',NULL),(7,42,'comic_update',NULL)`)
	insert := "INSERT INTO " + table + " AS n(uid,bid,kind) VALUES(7,42,'comic_update')"
	upsert := insert + " ON CONFLICT (uid,bid) WHERE kind='comic_update' AND read_at IS NULL DO UPDATE SET total=n.total+1"
	p.check("2", upsert+" RETURNING total")
	_, err := p.db.Exec(insert)
	requirePGError(t, err, "23505", "one_open_book")
	p.exec("UPDATE " + table + " SET read_at=now() WHERE kind='comic_update'")
	p.exec(insert)
	p.check("3", "SELECT count(*) FROM "+table+" WHERE read_at IS NOT NULL")
	p.exec("INSERT INTO " + table + " (uid,kind) VALUES (7,'comic_update'),(7,'comic_update')")
	p.check("2", "SELECT count(*) FROM "+table+" WHERE bid IS NULL")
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
	changed := strings.Replace(body, "'other'", "'reply'", 1)
	result = p.push(changed, true)
	if result.ChangeCount != 2 || strings.Contains(strings.Join(result.Statements, " "), "one_open_book") {
		t.Fatal(result)
	}
	p.requireNoop(changed)
}
