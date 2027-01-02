package golang

import (
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
)

func TestGeneratedIncludeQueries(t *testing.T) {
	result := compiler.CompileFile("include.gcorm", []byte(`
datasource db { provider="postgresql" url="unused" }
model Bucket {
 id Int @id
 tenant Int
 code String
 entries Entry[]
 @@unique([tenant,code])
 @@map("include_buckets")
}
model Entry {
 id Int @id
 tenant Int
 code String?
 label String @map("__gco_rank")
 bucket Bucket? @relation(fields:[tenant,code],references:[tenant,code])
 @@map("include_entries")
}
model Author {
 id Int @id
 posts Post[]
 profile Profile?
 @@map("include_authors")
}
model Post {
 id Int @id
 authorId Int @map("author_id")
 author Author @relation(fields:[authorId],references:[id])
 @@index([authorId])
 @@map("include_posts")
}
model Profile {
 id Int @id
 authorId Int @unique @map("author_id")
 author Author @relation(fields:[authorId],references:[id])
 @@map("include_profiles")
}
`))
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	src, err := os.ReadFile("testdata/include_test.go")
	if err != nil {
		t.Fatal(err)
	}
	advanced, err := os.ReadFile("testdata/relations_test.go")
	if err != nil {
		t.Fatal(err)
	}
	testGeneratedClientFiles(t, result.Schema, map[string]string{"include_test.go": string(src), "relations_test.go": string(advanced)})
}

// The relation loader must not depend on bulk, aggregate, raw, or locking helpers.
func TestSplitRelationsOnly(t *testing.T) {
	r := compiler.CompileFile("split.gcorm", []byte(`
datasource db { provider="sqlite" url="unused" }
generator go {
 provider="gco-go"
 features=["crud","relations"]
 splitClient=true
}
model Owner {
 id Int @id
 code String @unique
 children Child[]
 @@map("owners")
}
model Child {
 id Int @id
 code String?
 owner Owner? @relation(fields:[code],references:[code])
 @@index([code])
 @@map("children")
}
`))
	if r.HasErrors() {
		t.Fatal(r.Errors)
	}
	src, err := os.ReadFile("testdata/split_relations_test.go")
	if err != nil {
		t.Fatal(err)
	}
	testGeneratedClient(t, r.Schema, string(src))
}

func TestNamedInverseRelations(t *testing.T) {
	r := compiler.CompileFile("named.gcorm", []byte(`
datasource db { provider="postgresql" url="unused" }
model Person {
 id Int @id
 written Document[] @relation("writer")
 reviewed Document[] @relation(name:"reviewer")
}
model Document {
 id Int @id
 reviewerId Int
 writerId Int
 reviewer Person @relation("reviewer",fields:[reviewerId],references:[id])
 writer Person @relation("writer",fields:[writerId],references:[id])
}
`))
	if r.HasErrors() {
		t.Fatal(r.Errors)
	}
	relations := buildModelIncludes(r.Schema)["Person"]
	if len(relations) != 2 {
		t.Fatalf("expected two named relations, got %v", relations)
	}
	for _, rel := range relations {
		want := map[string]string{"written": "writerId", "reviewed": "reviewerId"}[rel.RelationName]
		if len(rel.Remote) != 1 || rel.Remote[0].Name != want {
			t.Fatalf("inverse %q must use %q", rel.RelationName, want)
		}
	}
	testGeneratedClient(t, r.Schema, `package client

import (
 "testing"
 "strings"
 "example.com/gentest/gen/query"
)
func TestNestedProjection(t *testing.T){
 c:=New(nil)
 b:=c.Document.Query().Include(query.Document.Writer.Fetch())
 q,err:=b.relation(c.Document,nil,[]string{"id"})
 if err!=nil{t.Fatal(err)}
 if !strings.Contains(q.cols,"writer_id") || strings.Contains(q.cols,"reviewer_id"){t.Fatal(q.cols)}
}
`)
}
