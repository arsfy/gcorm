package dbpush

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

func TestPostgresWidening(t *testing.T) {
	for _, tt := range []struct {
		live, target string
		safe         bool
	}{
		{"real", "Float", true},
		{"real", "Float @db.Float8", true},
		{"double precision", "Float @db.Float4", false},
		{"numeric(10,2)", "Decimal @db.Decimal(18,2)", true},
		{"numeric(10,2)", "Decimal @db.Decimal(12,4)", true},
		{"numeric(10,2)", "Decimal @db.Decimal(10,4)", false},
		{"numeric(10,2)", "Decimal @db.Decimal(20,1)", false},
		{"numeric(10,2)", "Decimal", true},
		{"numeric(65,30)", "Decimal @db.Decimal(70,32)", true},
		{"numeric(10,2)", "Decimal @db.Decimal", true},
		{"numeric", "Decimal @db.Decimal(70,32)", false},
		{"numeric(10,0)", "Decimal @db.Decimal(12)", true},
		{"timestamp(3) without time zone", "DateTime @db.Timestamp(6)", true},
		{"timestamp(3) with time zone", "DateTime @db.Timestamptz(6)", true},
		{"timestamp(3) with time zone", "DateTime", true},
		{"timestamp(3) without time zone", "DateTime @db.Timestamptz(6)", false},
		{"time(0) without time zone", "DateTime @db.Time(6)", true},
		{"time(5) without time zone", "DateTime @db.Time(2)", false},
		{"time(1) without time zone", "DateTime @db.Time(7)", false},
	} {
		t.Run(tt.live+" to "+tt.target, func(t *testing.T) {
			next := compileTestContent(t, "datasource db { provider = \"postgresql\" url = \"unused\" }\nmodel Item {\n id Int @id\n value "+tt.target+"\n}\n")
			target := next.Models[0].Fields[1]
			live := &ir.Field{Name: "value", Type: ir.FieldKindScalar}
			applyPostgresColumnType(live, tt.live, "", tt.live, target, nil)
			model := *next.Models[0]
			model.Fields = []*ir.Field{model.Fields[0], live}
			old := &ir.Schema{Datasource: next.Datasource, Models: []*ir.Model{&model}}
			cs := migrate.Diff(old, next)
			if len(cs.Changes) != 1 || cs.Changes[0].Type != migrate.AlterType || cs.Changes[0].Rollback != migrate.ReviewRequired {
				t.Fatalf("unexpected diff: %+v", cs.Changes)
			}
			if risks := riskyChanges(cs); (len(risks) == 0) != tt.safe {
				t.Fatalf("safe = %v, risks = %v, changes = %+v", tt.safe, risks, cs.Changes)
			}
		})
	}
}

func TestPostgresAppendAndNullability(t *testing.T) {
	schema := func(values, optional string) *ir.Schema {
		return compileTestContent(t, "datasource db { provider = \"postgresql\" url = \"unused\" }\nenum Role {\n"+values+"\n}\nmodel Item {\n id Int @id\n role Role"+optional+"\n}\n")
	}
	old := schema("A\nB @map(\"b\")", "")
	next := schema("A\nB @map(\"b\")\nC\nD", "?")
	cs := migrate.Diff(old, next)
	if len(cs.Changes) != 2 || len(riskyChanges(cs)) != 0 {
		t.Fatalf("expected safe append and DROP NOT NULL: %+v", cs.Changes)
	}
	sql, _, unsupported := upStatements(migrate.DDLGenerator{Dialect: "postgresql", Schema: next}, cs)
	if len(unsupported) != 0 || len(sql) != 3 || strings.Count(strings.Join(sql, " "), "ADD VALUE") != 2 || !strings.Contains(sql[2], "DROP NOT NULL") {
		t.Fatalf("unexpected SQL: %v, unsupported %v", sql, unsupported)
	}
	if got := riskyChanges(migrate.Diff(next, old)); len(got) != 2 {
		t.Fatalf("expected both reverse changes to require force: %v", got)
	}
	for _, values := range []string{"A\nC\nB @map(\"b\")", "B @map(\"b\")\nA\nC", "A\nB @map(\"changed\")\nC"} {
		if got := riskyChanges(migrate.Diff(old, schema(values, "?"))); len(got) != 1 || !strings.Contains(got[0], "AlterEnum") {
			t.Fatalf("expected enum review for %q: %v", values, got)
		}
	}
}

func TestPostgresPushLosslessChanges(t *testing.T) {
	p := openPostgresPushDB(t)
	const original = `enum Role {
  USER
}
model Item {
  id Int @id
  role Role
  score Float @db.Float4
  price Decimal @db.Decimal(10,2)
  atTime DateTime @db.Time(0) @map("at_time")
  created DateTime @db.Timestamp(3)
  updated DateTime @db.Timestamptz(3)
}`
	p.push(original, false)
	p.exec(`INSERT INTO "Item" VALUES (1, 'USER', 1.5, 99999999.99, '12:30', '2025-01-01 12:30:00.123', '2025-01-01 12:30:00.123+00')`)
	next := strings.NewReplacer("USER", "USER\n  ADMIN", "role Role", "role Role?", "Float4", "Float8", "10,2", "12,4", "(0)", "(6)", "(3)", "(6)").Replace(original)
	p.push(next, false)
	p.requireNoop(next)
	p.check("1", `SELECT count(*) FROM "Item" WHERE role = 'USER' AND score = 1.5 AND price = 99999999.99
		AND "at_time" = '12:30' AND created = '2025-01-01 12:30:00.123' AND updated = '2025-01-01 12:30:00.123+00'`)
}
