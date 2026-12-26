package compiler

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompileReservedMetadataNames(t *testing.T) {
	check := func(provider, decl string, reserved bool) {
		t.Helper()
		source := fmt.Sprintf("datasource db { provider=%q url=\"unused\" }\n%s", provider, decl)
		result := CompileFile("metadata.gcorm", []byte(source))
		if reserved {
			errors := fmt.Sprint(result.Errors)
			if !strings.Contains(errors, "reserved GCORM internal table") || !strings.Contains(errors, "metadata.gcorm:") {
				t.Errorf("%s %s: %s", provider, decl, errors)
			}
		} else if result.HasErrors() {
			t.Errorf("%s %s: %v", provider, decl, result.Errors)
		}
	}
	for _, provider := range []string{"postgresql", "mysql", "sqlite"} {
		table := func(name string) string { return fmt.Sprintf("model Entry {\n id Int @id\n @@map(%q)\n}", name) }
		for _, name := range []string{"__gco_migrations", "__gco_schema_pushes"} {
			check(provider, table(name), true)
		}
		for _, name := range []string{"__gco_seeds", "__gco_unmanaged_indexes", "__gco_objects"} {
			check(provider, table(name), provider == "postgresql")
		}
		check(provider, table("__gco_notes"), false)
		check(provider, `model Entry {
 id Int @id
 @@index([id], name:"__gco_migrations")
}`, provider != "mysql")
	}
	check("sqlite", `model Entry { id Int @id @@map("__GCO_MIGRATIONS") }`, true)
	check("postgresql", `enum Role { ADMIN @@map("__gco_objects") }`, true)
}
