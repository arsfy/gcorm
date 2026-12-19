package dbpush

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

func TestMySQLWidening(t *testing.T) {
	for _, tt := range []struct {
		live, target string
		safe         bool
	}{
		{"tinyint", "SmallInt", true},
		{"tinyint unsigned", "Int @db.UnsignedSmallInt", true},
		{"smallint unsigned", "Int @db.UnsignedMediumInt", true},
		{"mediumint unsigned", "Int @db.UnsignedInt", true},
		{"smallint", "Int @db.MediumInt", true},
		{"mediumint", "Int", true},
		{"int(11)", "BigInt", true},
		{"int unsigned", "BigInt @db.UnsignedBigInt", true},
		{"int unsigned", "BigInt", true},
		{"int", "BigInt @db.UnsignedBigInt", false},
		{"int unsigned", "Int", false},
		{"bigint unsigned", "BigInt", false},
		{"tinyint(1)", "Int", false},
		{"float", "Float", true},
		{"double", "Float @db.Float", false},
		{"decimal(10,2)", "Decimal @db.Decimal(12,4)", true},
		{"decimal(10,2)", "Decimal @db.Decimal(10,4)", false},
		{"decimal(10,2)", "Decimal @db.Decimal(20,1)", false},
		{"decimal(10,2)", "Decimal @db.Decimal(66,3)", false},
		{"datetime(3)", "DateTime @db.DateTime(6)", true},
		{"datetime", "DateTime", true},
		{"time", "DateTime @db.Time(6)", true},
		{"timestamp(3)", "DateTime @db.Timestamp(6)", true},
		{"timestamp(3)", "DateTime @db.DateTime(6)", false},
		{"time(6)", "DateTime @db.Time", false},
		{"tinytext", "String @db.Text", true},
		{"text", "String @db.MediumText", true},
		{"mediumtext", "String @db.LongText", true},
		{"mediumblob", "Bytes", true},
		{"blob", "Bytes @db.TinyBlob", false},
		{"text", "Bytes @db.LongBlob", false},
		{"varchar(255)", "String @db.VarChar(500)", true},
	} {
		t.Run(tt.live+" to "+tt.target, func(t *testing.T) {
			next := compileTestContent(t, "datasource db { provider = \"mysql\" url = \"unused\" }\nmodel Item {\n id Int @id\n value "+tt.target+"\n}\n")
			model := *next.Models[0]
			base, _, _ := strings.Cut(tt.live, "(")
			base, _, _ = strings.Cut(base, " ")
			f := &ir.Field{Name: "value", Type: ir.FieldKindScalar, ScalarType: mysqlScalarType(base, tt.live)}
			applyMySQLColumnType(f, tt.live, model.Fields[1])
			model.Fields = []*ir.Field{model.Fields[0], f}
			cs := migrate.Diff(&ir.Schema{Datasource: next.Datasource, Models: []*ir.Model{&model}}, next)
			if len(cs.Changes) != 1 || cs.Changes[0].Type != migrate.AlterType || (len(riskyChanges(cs)) == 0) != tt.safe {
				t.Fatalf("unexpected changes: %+v, risks: %v", cs.Changes, riskyChanges(cs))
			}
		})
	}
}

func TestPushMySQLWidening(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const original = `datasource db { provider = "mysql" url = "unused" }
enum Role {
 USER
 ADMIN @map("admin")
}
model Item {
 id Int @id
 role Role @default(USER)
 score Float @db.Float
 amount Decimal @db.Decimal(10,2)
 counter Int @db.UnsignedInt
 created DateTime @db.DateTime(3) @default(now())
 note String @db.TinyText
 content Bytes @db.TinyBlob
 seq Int @db.MediumInt
 @@map("items")
}`
	push := func(schema string) *Result {
		t.Helper()
		res, err := Push(t.Context(), db, Options{SchemaFS: triggerFS(schema), DatabaseURL: dsn})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	push(original)
	if !push(original).Noop {
		t.Fatal("original schema did not converge")
	}
	_, err := db.Exec("INSERT INTO items VALUES (1,'admin',1.5,99999999.99,4294967295,'2025-01-01 12:30:00.123','hello',X'FF00',-8388608)")
	if err != nil {
		t.Fatal(err)
	}
	next := strings.NewReplacer(
		"ADMIN @map(\"admin\")", "ADMIN @map(\"admin\")\n OWNER",
		"role Role", "role Role?",
		"@db.Float", "@db.Double",
		"10,2", "12,4",
		"Int @db.UnsignedInt", "BigInt",
		"DateTime(3)", "DateTime(6)",
		"TinyText", "MediumText",
		"TinyBlob", "LongBlob",
		"Int @db.MediumInt", "Int",
	).Replace(original)
	if push(next).Noop || !push(next).Noop {
		t.Fatal("widening did not apply and converge")
	}
	var count int
	err = db.QueryRow(`SELECT count(*) FROM items WHERE role='admin' AND score=1.5 AND amount=99999999.99
		AND counter=4294967295 AND created='2025-01-01 12:30:00.123' AND note='hello' AND content=X'FF00' AND seq=-8388608`).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("data not preserved: count %d, err %v", count, err)
	}
	if _, err := db.Exec(`INSERT INTO items (id, role, score, amount, counter, note, content, seq)
		VALUES (2, 'OWNER', 1.5, 1, 1, 'test', X'00', 1)`); err != nil {
		t.Fatalf("new enum label and datetime default: %v", err)
	}
	if _, err := Push(t.Context(), db, Options{SchemaFS: triggerFS(original), DatabaseURL: dsn}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected narrowing refusal, got %v", err)
	}
}

func TestPushMySQLModifyRequiresReview(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const schema = `datasource db { provider = "mysql" url = "unused" }
enum Role {
 USER
 ADMIN
}
model Item {
 id Int @id
 role Role
 other Role
 value Int
 updated DateTime
 @@map("items")
}`
	push := func(content string) error {
		t.Helper()
		_, err := Push(t.Context(), db, Options{SchemaFS: triggerFS(content), DatabaseURL: dsn})
		return err
	}
	if err := push(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE items MODIFY value INT NOT NULL COMMENT 'keep', MODIFY updated DATETIME(3) NOT NULL ON UPDATE CURRENT_TIMESTAMP(3)"); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{strings.Replace(schema, "value Int", "value BigInt", 1), strings.Replace(schema, "updated DateTime", "updated DateTime?", 1)} {
		if err := push(next); err == nil || !strings.Contains(err.Error(), "--force") {
			t.Fatalf("expected column review, got %v", err)
		}
	}
	if _, err := db.Exec("ALTER TABLE items MODIFY other ENUM('USER','ADMIN','EXTERNAL') NOT NULL"); err != nil {
		t.Fatal(err)
	}
	if err := push(strings.Replace(schema, " ADMIN", " ADMIN\n OWNER", 1)); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected enum review, got %v", err)
	}
}
