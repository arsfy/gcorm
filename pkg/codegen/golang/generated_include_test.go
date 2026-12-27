package golang

import (
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
)

func TestGeneratedIncludeQueries(t *testing.T) {
	result := compiler.CompileFile("include.gcorm", []byte(`
datasource db { provider="postgresql" url="unused" }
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
	testGeneratedClient(t, result.Schema, string(src))
}
