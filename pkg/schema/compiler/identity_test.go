package compiler

import (
	"fmt"
	"testing"
)

func TestCompileIdentity(t *testing.T) {
	for _, tt := range []struct{ provider, field string }{
		{"sqlite", "Int @identity(Always)"}, {"mysql", "Int @identity(ByDefault)"}, {"postgresql", "Int? @identity(Always)"},
		{"postgresql", "BigInt[] @identity(Always)"}, {"postgresql", "String @identity(Always)"}, {"postgresql", "Int @identity(Always) @identity(ByDefault)"}, {"postgresql", "Int @identity(Always) @default(1)"}, {"postgresql", "Int @identity(Mode)"}, {"postgresql", "Int @identity(\"Always\")"},
	} {
		if r := CompileFile("bad.gcorm", []byte(fmt.Sprintf(`datasource db {provider=%q url="unused"}
 model Test {
 id %s
 }`, tt.provider, tt.field))); !r.HasErrors() {
			t.Error(tt)
		}
	}
}
