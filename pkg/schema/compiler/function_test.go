package compiler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

func TestCompileFunctions(t *testing.T) {
	const body = `function First {
 schema="inbox"
 name="f"
 parameters=[param("id","int8")]
 returns="int8"
 language="sql"
 body="SELECT id;"
 dependsOn=[]
 }`
	r := CompileFile("test.gcorm", []byte(body))
	if r.HasErrors() || r.Schema.Functions[0].InputTypes() != "bigint" || r.Schema.Functions[0].Returns != "bigint" {
		t.Fatal(r.Errors)
	}
	doc, err := parser.Parse("test.gcorm", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	rendered := formatter.Format(doc)
	doc, err = parser.Parse("test.gcorm", []byte(rendered))
	if err != nil || rendered != formatter.Format(doc) {
		t.Fatal(rendered, err)
	}
	change := func(old, new string) string { return strings.ReplaceAll(body, old, new) }
	for _, src := range []string{
		body + "\n" + strings.ReplaceAll(change("First", "Other"), "int8", "bigint"),
		change("int8", "custom_type"), change("param(", "out("), change("int8", "bigint); DROP TABLE x;--"), change("returns=", "security="),
		change("[]", "[Missing]"), change("[]", "[First]"), change("sql", "python"), change("returns=\"int8\"", "returns=\"trigger\""),
		`datasource db { provider="mysql" url="unused" }` + "\n" + body,
	} {
		if got := CompileFile("bad.gcorm", []byte(src)); !got.HasErrors() || !strings.Contains(fmt.Sprint(got.Errors), "bad.gcorm:") {
			t.Fatalf("accepted %s: %v", src, got.Errors)
		}
	}
}
