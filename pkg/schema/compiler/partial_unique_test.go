package compiler

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompilePartialUnique(t *testing.T) {
	compile := func(provider, attr string) *CompileResult {
		return CompileFile("notice.gcorm", []byte(fmt.Sprintf(`datasource db {provider = %q url = "unused"}
 model Notice {
 id Int @id
 uid Int
 %s
 }`, provider, attr)))
	}
	for _, provider := range []string{"postgresql", "sqlite"} {
		r := compile(provider, `@@unique([uid], name:"open", where:"id > 0")`)
		if r.HasErrors() {
			t.Fatal(r.Errors)
		}
		m := r.Schema.Models[0]
		if len(m.UniqueConstraints) != 0 || len(m.Indexes) != 1 || !m.Indexes[0].IsUnique || m.Indexes[0].Where != "id > 0" {
			t.Fatalf("%+v", m)
		}
	}
	for _, tt := range []struct{ provider, attr, want string }{
		{"sqlite", `@@unique([uid],name:"open",where:"id > 0; DELETE FROM Notice")`, "statement delimiter"},
		{"postgresql", `@@unique([uid],name:"open",where:"id > 0",expression:"coalesce(uid,0)); DROP TABLE t; --")`, "@@unique expression"},
		{"sqlite", `@@unique([uid],name:"open",where:"id > 0",expression:"lower(uid)")`, "only supported by postgresql"},
		{"mysql", `@@unique([uid],name:"open",where:"id>0")`, "not supported by mysql"},
		{"postgresql", `@@unique([uid],where:"uid>0")`, "explicit non-empty name"},
		{"postgresql", `@@unique([uid],name:"bad",where:" ")`, "non-empty SQL"},
		{"postgresql", `@@unique([uid],name:"bad",where:true)`, "non-empty SQL"},
		{"postgresql", `@@unique([uid],name:"bad",where:"a",where:"b")`, "duplicate @@unique"},
		{"postgresql", `@@index([uid],unique:true)`, "use @@unique"},
		{"postgresql", `@@id([uid],where:"a")`, "unknown @@id"},
		{"postgresql", `@@unique([uid],name:"open",where:"id>0")
 }
 model Child {
 id Int @id
 parent Notice @relation(fields:[id],references:[uid])`, "must match an id or unique"},
	} {
		r := compile(tt.provider, tt.attr)
		if got := fmt.Sprint(r.Errors); !strings.Contains(got, tt.want) || !strings.Contains(got, "notice.gcorm:") {
			t.Errorf("%s: %s", tt.attr, got)
		}
	}
}

func TestCompileIndexOwnership(t *testing.T) {
	for _, attr := range []string{`@@unmanagedIndex("Item_pkey")`, `@@unmanagedIndex("idx_Item_id") @@index([id])`, `@@unmanagedIndex("x") @@unmanagedIndex("x")`, `@@unmanagedIndex("x") @@unique([id],name:"x")`, `@@unmanagedIndex("")`, `@@unmanagedIndex(name:"x")`} {
		r := CompileFile("bad.gcorm", []byte("model Item { id Int @id\n"+attr+"\n}"))
		if !strings.Contains(fmt.Sprint(r.Errors), "@@unmanagedIndex") {
			t.Errorf("%s: %v", attr, r.Errors)
		}
	}
}

func TestCompilePhysicalIndexNames(t *testing.T) {
	const partial = `@@unique([userId], name:"open", where:"user_id > 0")`
	for _, tc := range []struct{ provider, attributes, problem string }{
		{"postgresql", `token String @unique
 @@unique([token], name:"uq_orders_token")`, ""},
		{"postgresql", `token String @unique
 @@unique([token], name:"uq_orders_token", where:"id > 0")`, "duplicate index name"},
		{"postgresql", partial + ` @@index([id], name:"open")`, "duplicate index name"},
		{"postgresql", partial + ` @@unique([id], name:"open")`, "duplicate index name"},
		{"postgresql", partial + ` @@unique([userId], name:"open", where:"user_id < 0")`, "duplicate index name"},
		{"postgresql", partial + ` @@unique([userId], name:"closed", where:"user_id < 0")`, ""},
		{"postgresql", `@@unique([userId],name:"open",where:"id>0",expression:"id+1",expressions:["id+2"])`, "duplicate @@unique"},
		{"postgresql", `@@index([id],name:"a",name:"b")`, "duplicate @@index"},
		{"postgresql", `@@index([userId, mapped]) @@unmanagedIndex("idx_orders_user_id_amount")`, "conflicts"},
		{"postgresql", `@@unique([userId]) @@unmanagedIndex("uq_orders_user_id")`, "conflicts"},
		{"postgresql", `@@unmanagedIndex("open") } model Second {
 id Int @id
 @@index([id], name:"open")`, "conflicts"},
		{"postgresql", partial + ` @@schema("a") } model Second {
 id Int @id
 @@schema("b")
 @@index([id], name:"open")`, ""},
		{"sqlite", partial + ` } model Second {
 id Int @id
 @@index([id], name:"OPEN")`, "duplicate index name"},
		{"mysql", `@@index([userId], name:"open") } model Second {
 id Int @id
 @@index([id], name:"open")`, ""},
	} {
		source := fmt.Sprintf(`datasource db { provider=%q url="unused" }
model Order {
 id Int @id
 userId Int
 mapped Int @map("amount")
 @@map("orders")
 %s
}`, tc.provider, tc.attributes)
		got := CompileFile("index.gcorm", []byte(source))
		if got.HasErrors() != (tc.problem != "") || !strings.Contains(fmt.Sprint(got.Errors), tc.problem) {
			t.Errorf("%s: %s: %v", tc.provider, tc.attributes, got.Errors)
		}
	}
}
