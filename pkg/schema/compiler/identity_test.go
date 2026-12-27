package compiler

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompileIdentity(t *testing.T) {
	for _, field := range []string{
		"SmallInt @id @identity(Always)",
		"Int @id @identity(ByDefault)",
		"BigInt @id @identity(Always)",
	} {
		r := CompileFile("good.gcorm", []byte(fmt.Sprintf("datasource db {provider=\"postgresql\" url=\"unused\"}\nmodel Test {\n id %s\n}", field)))
		if r.HasErrors() {
			t.Errorf("%s: %v", field, r.Errors)
		}
	}
	for _, tt := range []struct{ provider, field, want string }{
		{"sqlite", "Int @identity(Always)", "only supported by postgresql"},
		{"mysql", "Int @identity(ByDefault)", "only supported by postgresql"},
		{"postgresql", "Int? @identity(Always)", "non-null scalar Int, SmallInt or BigInt"},
		{"postgresql", "BigInt[] @identity(Always)", "non-null scalar Int, SmallInt or BigInt"},
		{"postgresql", "String @identity(Always)", "non-null scalar Int, SmallInt or BigInt"},
		{"postgresql", "Int @identity(Always) @identity(ByDefault)", "duplicate @identity"},
		{"postgresql", "Int @identity(Always) @default(1)", "conflicts with @default or generated columns"},
		{"postgresql", `Int @identity(Always) @generated("1")`, "conflicts with @default or generated columns"},
		{"postgresql", "Int @identity(Mode)", "expected @identity(Always) or @identity(ByDefault)"},
		{"postgresql", `Int @identity("Always")`, "expected @identity(Always) or @identity(ByDefault)"},
	} {
		r := CompileFile("bad.gcorm", []byte(fmt.Sprintf(`datasource db {provider=%q url="unused"}
 model Test {
 id %s
 }`, tt.provider, tt.field)))
		msg := fmt.Sprint(r.Errors)
		if !r.HasErrors() || !strings.Contains(msg, "bad.gcorm:") || !strings.Contains(msg, tt.want) {
			t.Errorf("%+v: got %v", tt, r.Errors)
		}
	}
}
