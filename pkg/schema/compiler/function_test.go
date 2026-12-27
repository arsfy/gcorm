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
 schema="aux"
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
	if r.Schema.Functions[0].EffectiveVolatility() != "Volatile" {
		t.Fatal("omitted volatility must default to Volatile")
	}
	for _, v := range []string{"Volatile", "Stable", "Immutable"} {
		src := change("dependsOn", "volatility="+v+"\n dependsOn")
		doc, err := parser.Parse("test.gcorm", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		formatted := formatter.Format(doc)
		got := CompileFile("test.gcorm", []byte(formatted))
		if got.HasErrors() || got.Schema.Functions[0].Volatility != v {
			t.Fatalf("%s: %v", formatted, got.Errors)
		}
	}
	for _, mode := range []string{"Safe", "Restricted", "Unsafe"} {
		src := change("dependsOn", "parallel="+mode+"\n strict=true\n dependsOn")
		doc, err := parser.Parse("test.gcorm", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		got := CompileFile("test.gcorm", []byte(formatter.Format(doc)))
		if got.HasErrors() || got.Schema.Functions[0].Parallel != mode || !got.Schema.Functions[0].Strict {
			t.Fatalf("%s: %v", src, got.Errors)
		}
	}
	twoNodeCycle := `function Alpha {
 schema="aux"
 name="alpha"
 parameters=[]
 returns="void"
 language="sql"
 body="SELECT 1;"
 dependsOn=[Beta]
}
function Beta {
 schema="aux"
 name="beta"
 parameters=[]
 returns="void"
 language="sql"
 body="SELECT 1;"
 dependsOn=[Alpha]
}`
	for _, tc := range []struct {
		src  string
		want string
	}{
		{body + "\n" + strings.ReplaceAll(change("First", "Other"), "int8", "bigint"), "duplicates the PostgreSQL signature"},
		{change("int8", "custom_type"), "unsupported"},
		{change("param(", "out("), "param("},
		{change("int8", "bigint); DROP TABLE x;--"), "unsupported"},
		{change(`returns="int8"`, "returns=\"int8\"\n security=\"definer\""), "unknown function option security"},
		{change("[]", "[Missing]"), `unknown dependency "Missing"`},
		{change("[]", "[First]"), "cyclic function dependency: First -> First"},
		{twoNodeCycle, "Alpha -> Beta -> Alpha"},
		{change("sql", "python"), "language"},
		{change("dependsOn=[]", `strict="true"`), "function strict"},
		{change("dependsOn=[]", "strict=false\n strict=true"), "duplicate function option strict"},
		{change("dependsOn=[]", "parallel=Always"), "function parallel"},
		{change("dependsOn=[]", `parallel="Safe"`), "function parallel"},
		{change("dependsOn=[]", "volatility=Unstable"), "function volatility"},
		{change("dependsOn=[]", `volatility="Immutable"`), "function volatility"},
		{change("dependsOn=[]", "volatility=Immutable\n volatility=Stable"), "duplicate function option volatility"},
		{`datasource db { provider="sqlite" url="unused" }` + "\n" + change("dependsOn=[]", "volatility=Immutable"), "only supported by postgresql"},
		{change(`returns="int8"`, `returns="trigger"`), "trigger"},
		{`datasource db { provider="mysql" url="unused" }` + "\n" + body, "only supported by postgresql"},
	} {
		got := CompileFile("bad.gcorm", []byte(tc.src))
		msg := fmt.Sprint(got.Errors)
		if !got.HasErrors() || !strings.Contains(msg, "bad.gcorm:") || !strings.Contains(msg, tc.want) {
			t.Fatalf("expected error containing %q for:\n%s\ngot: %v", tc.want, tc.src, got.Errors)
		}
	}
}
