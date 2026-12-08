package parser

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

func TestParserAdjacencyRules(t *testing.T) {
	t.Run("space before optional modifier fails", func(t *testing.T) {
		src := `model User {
  id   String @id
  name String ?
}`
		_, err := Parse("test.gcorm", []byte(src))
		if err == nil {
			t.Fatal("expected parse error for space before '?'")
		}
	})

	t.Run("space before list modifier fails", func(t *testing.T) {
		src := `model User {
  id   String @id
  tags String []
}`
		_, err := Parse("test.gcorm", []byte(src))
		if err == nil {
			t.Fatal("expected parse error for space before '[]'")
		}
	})

	t.Run("space inside list brackets fails", func(t *testing.T) {
		src := `model User {
  id   String @id
  tags String[ ]
}`
		_, err := Parse("test.gcorm", []byte(src))
		if err == nil {
			t.Fatal("expected parse error for space inside '[ ]'")
		}
	})

	t.Run("space after @ fails", func(t *testing.T) {
		src := `model User {
  id String @ id
}`
		_, err := Parse("test.gcorm", []byte(src))
		if err == nil {
			t.Fatal("expected parse error for space after '@'")
		}
	})

	t.Run("space around dot in attribute name fails", func(t *testing.T) {
		for _, src := range []string{
			"model User {\n  id String @db .VarChar(10)\n}",
			"model User {\n  id String @db. VarChar(10)\n}",
		} {
			if _, err := Parse("test.gcorm", []byte(src)); err == nil {
				t.Fatalf("expected parse error for %q", src)
			}
		}
	})

	t.Run("space before attribute parens does not attach args", func(t *testing.T) {
		src := `model User {
  id String @default (uuid())
}`
		_, err := Parse("test.gcorm", []byte(src))
		if err == nil {
			t.Fatal("expected parse error for space between attribute name and '('")
		}
	})

	t.Run("horizontal space before function call parens succeeds", func(t *testing.T) {
		src := `datasource db {
  provider = "postgresql"
  url      = env ("DATABASE_URL")
}`
		doc, err := Parse("test.gcorm", []byte(src))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(doc.Datasources) != 1 || len(doc.Datasources[0].Entries) != 2 {
			t.Fatalf("unexpected datasource AST: %#v", doc.Datasources)
		}
		fn, ok := doc.Datasources[0].Entries[1].Value.(ast.FunctionCall)
		if !ok || fn.Name != "env" || len(fn.Args) != 1 {
			t.Fatalf("expected FunctionCall env(...), got %#v", doc.Datasources[0].Entries[1].Value)
		}
	})

	t.Run("newline before parens is not a function call", func(t *testing.T) {
		src := `datasource db {
  provider = "postgresql"
  url      = env
  ("DATABASE_URL")
}`
		_, err := Parse("test.gcorm", []byte(src))
		if err == nil {
			t.Fatal("expected parse error when newline separates ident and '('")
		}
	})
}

func TestLexerAndParserUnicodeAndEscapes(t *testing.T) {
	src := `/// 用户模型注释
model User {
  id    String @id @default("你好世界")
  label String @default("a\nb\t\"c\"\\d你好")
  score Int    @default(-42)
  ratio Float  @default(-3.14)
  flag  Boolean @default(false)
}`
	doc, err := Parse("unicode.gcorm", []byte(src))
	if err != nil {
		t.Fatalf("Parse() error: %v", err)
	}
	if len(doc.Models) != 1 {
		t.Fatalf("models = %d, want 1", len(doc.Models))
	}
	m := doc.Models[0]
	if len(m.Comments) != 1 || m.Comments[0].Text != "用户模型注释" {
		t.Fatalf("comments = %#v", m.Comments)
	}

	// Check unescaped Unicode string value & rune-accurate span.
	idDefault := m.Fields[0].Attributes[1].Args[0].Value.(ast.StringLiteral)
	if idDefault.Value != "你好世界" {
		t.Fatalf("idDefault = %q, want %q", idDefault.Value, "你好世界")
	}
	// Column span of `"你好世界"` is 6 runes (2 quotes + 4 CJK chars).
	if gotCols := idDefault.Span.End.Column - idDefault.Span.Start.Column; gotCols != 6 {
		t.Fatalf("Unicode string column width = %d, want 6", gotCols)
	}
	// Byte span is 2 + 4*3 = 14 bytes.
	if gotBytes := idDefault.Span.End.Offset - idDefault.Span.Start.Offset; gotBytes != 14 {
		t.Fatalf("Unicode string byte width = %d, want 14", gotBytes)
	}

	// Check escaped Unicode string value.
	labelDefault := m.Fields[1].Attributes[0].Args[0].Value.(ast.StringLiteral)
	wantLabel := "a\nb\t\"c\"\\d你好"
	if labelDefault.Value != wantLabel {
		t.Fatalf("labelDefault = %q, want %q", labelDefault.Value, wantLabel)
	}

	// Check negative int, negative float, bool.
	if num := m.Fields[2].Attributes[0].Args[0].Value.(ast.NumberLiteral); num.Value != "-42" {
		t.Fatalf("score default = %q", num.Value)
	}
	if num := m.Fields[3].Attributes[0].Args[0].Value.(ast.NumberLiteral); num.Value != "-3.14" {
		t.Fatalf("ratio default = %q", num.Value)
	}
	if b := m.Fields[4].Attributes[0].Args[0].Value.(ast.BooleanLiteral); b.Value != false {
		t.Fatalf("flag default = %v", b.Value)
	}
}

func TestLexerUnterminatedAndInvalidStrings(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr string
	}{
		{"eof ascii", `model A { x String @default("abc`, "unterminated string literal"},
		{"newline ascii", "model A { x String @default(\"abc\n\") }", "unterminated string literal"},
		{"eof unicode", `model A { x String @default("你好`, "unterminated string literal"},
		{"newline unicode", "model A { x String @default(\"你好\n\") }", "unterminated string literal"},
		{"eof after backslash", `model A { x String @default("abc\`, "unterminated string literal"},
		{"invalid escape", `model A { x String @default("abc\q") }`, "invalid escape sequence"},
		{"unexpected non-ascii symbol", "model A { x String § }", "unexpected character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("bad.gcorm", []byte(tc.src))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Parse() err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestLexerTokenizePreservesWhitespaceAndMatchesSource(t *testing.T) {
	src := "model User {\n  id   String @id // 注释\n  name String?\n}\n"
	lex := NewLexer("ws.gcorm", []byte(src))
	tokens, err := lex.Tokenize()
	if err != nil {
		t.Fatalf("Tokenize() error: %v", err)
	}
	var rebuilt strings.Builder
	wsCount := 0
	for _, tok := range tokens {
		if tok.Type == TokenWhitespace {
			wsCount++
		}
		if tok.Type != TokenEOF {
			rebuilt.WriteString(tok.Value)
		}
	}
	if wsCount == 0 {
		t.Fatal("Tokenize() must preserve TokenWhitespace tokens")
	}
	if rebuilt.String() != src {
		t.Fatalf("rebuilt source mismatch:\ngot:  %q\nwant: %q", rebuilt.String(), src)
	}
}

func TestParseConcurrentTokenPoolIsolation(t *testing.T) {
	const goroutines = 16
	const iters = 50
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			modelName := fmt.Sprintf("Model%d", id)
			src := []byte(fmt.Sprintf(`
model %s {
  id    String @id @default(uuid())
  email String @unique
  count Int    @default(%d)
  @@map("table_%d")
}
`, modelName, id, id))
			for i := 0; i < iters; i++ {
				doc, err := Parse(fmt.Sprintf("f%d.gcorm", id), src)
				if err != nil {
					errCh <- fmt.Errorf("goroutine %d iter %d: %w", id, i, err)
					return
				}
				if len(doc.Models) != 1 || doc.Models[0].Name != modelName {
					errCh <- fmt.Errorf("goroutine %d iter %d: got model %#v, want %s", id, i, doc.Models, modelName)
					return
				}
				if len(doc.Models[0].Fields) != 3 {
					errCh <- fmt.Errorf("goroutine %d iter %d: fields=%d", id, i, len(doc.Models[0].Fields))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestParseMultiSingleAndMixedFiles(t *testing.T) {
	// Single file fast path
	ds, err := ParseMulti(map[string][]byte{
		"a.gcorm": []byte("model A { id String @id }\n"),
	})
	if err != nil || len(ds.Documents) != 1 || ds.Files[0] != "a.gcorm" {
		t.Fatalf("single file ParseMulti = (%#v, %v)", ds, err)
	}

	// Single file with error
	dsErr, err := ParseMulti(map[string][]byte{
		"bad.gcorm": []byte(`model A { id String @default("unterminated }`),
	})
	if err == nil || len(dsErr.Documents) != 0 {
		t.Fatalf("expected error and 0 documents, got (%#v, %v)", dsErr, err)
	}

	// Multi-file deterministic ordering + partial error skipping
	dsMix, err := ParseMulti(map[string][]byte{
		"z.gcorm":   []byte("model Z { id String @id }\n"),
		"a.gcorm":   []byte("model A { id String @id }\n"),
		"bad.gcorm": []byte(`model Bad { x String @default("unterminated`),
	})
	if err == nil {
		t.Fatal("expected error from bad.gcorm")
	}
	if len(dsMix.Documents) != 2 || dsMix.Files[0] != "a.gcorm" || dsMix.Files[1] != "z.gcorm" {
		t.Fatalf("mixed ParseMulti docs = %#v, files = %#v", dsMix.Documents, dsMix.Files)
	}
}
