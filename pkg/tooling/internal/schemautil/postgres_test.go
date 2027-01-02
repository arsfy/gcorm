package schemautil

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func TestImplicitPostgresPhysicalNames(t *testing.T) {
	long := strings.Repeat("名", 21) + "x"
	m := &ir.Model{Name: "M", DBName: long, Schema: long,
		Fields: []*ir.Field{{Name: "a", DBName: long}, {Name: "b", DBName: long + "b"}},
		Checks: []*ir.Check{{Name: long}}, Relations: []*ir.Relation{{ConstraintName: long + "fk"}},
	}
	s := &ir.Schema{Models: []*ir.Model{m}, Enums: []*ir.Enum{{Name: "E", DBName: long}},
		Functions: []*ir.Function{{Name: "F", DBName: long}}}
	err := ValidateImplicitPostgresNames(s)
	for _, part := range []string{"63 bytes", "schema name", "table name", "column name", "enum name", "function name", "check constraint name", "foreign key name", "collide"} {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("missing %q in %v", part, err)
		}
	}
	s.Datasource = &ir.Datasource{Provider: "sqlite"}
	if err := ValidateImplicitPostgresNames(s); err != nil {
		t.Fatal(err)
	}
}

func TestImplicitPostgresNameScopes(t *testing.T) {
	m := &ir.Model{Name: "A", Fields: []*ir.Field{{Name: "id"}}, PrimaryKey: &ir.PrimaryKey{Fields: []string{"id"}}}
	s := &ir.Schema{Models: []*ir.Model{m, {Name: "B", Fields: m.Fields}},
		Functions: []*ir.Function{{DBName: "f"}, {DBName: "f", Parameters: []ir.Parameter{{Type: "int"}}}}}
	if err := ValidateImplicitPostgresNames(s); err != nil {
		t.Fatal(err)
	}
	s.Models[1].Indexes = []*ir.Index{{Name: "A_pkey"}}
	if err := ValidateImplicitPostgresNames(s); err == nil || !strings.Contains(err.Error(), "collide") {
		t.Fatal(err)
	}
}

func TestImplicitSequenceCollision(t *testing.T) {
	f := &ir.Field{Name: "id", DBName: "key", Default: &ir.DefaultValue{IsFunction: true, FuncName: "autoincrement"}}
	s := &ir.Schema{Models: []*ir.Model{{Name: "A", DBName: "records", Fields: []*ir.Field{f}}, {Name: "records_key_seq"}}}
	if err := ValidateImplicitPostgresNames(s); err == nil || !strings.Contains(err.Error(), "records_key_seq") {
		t.Fatal(err)
	}
	s.Models[1].Schema = "other"
	if err := ValidateImplicitPostgresNames(s); err != nil {
		t.Fatal(err)
	}
	if got := postgresSequenceName(strings.Repeat("a", 63), "id"); len(got) != 63 || !strings.HasSuffix(got, "_id_seq") {
		t.Fatal(got)
	}
}
