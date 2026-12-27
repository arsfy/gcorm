package compiler

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompileCheck(t *testing.T) {
	compile := func(provider, attr string) *CompileResult {
		return CompileFile("check.gcorm", []byte(fmt.Sprintf(`datasource db {provider=%q url="unused"}
 model RunState {
 id Int @id
 %s
 }`, provider, attr)))
	}
	const good = `@@check(name:"positive",expression:"id > 0")`
	r := compile("postgresql", good)
	if r.HasErrors() || len(r.Schema.Models[0].Checks) != 1 || r.Schema.Models[0].Checks[0].Span.Start.File != "check.gcorm" {
		t.Fatal(r.Errors)
	}
	for _, provider := range []string{"mysql", "sqlite"} {
		if !compile(provider, good).HasErrors() {
			t.Fatal(provider)
		}
	}
	for _, attr := range []string{good + "\n" + good, `@@check(expression:"id > 0")`, `@@check(name:"a",expression:" ")`, `@@check(name:"a",expression:"true);DROP TABLE x;--")`, `@@check(name:"a",expression:"true",validate:false)`, `@@check(name:"a",expression:"true",name:"b")`, `@@check(name:"",expression:true)`} {
		if got := fmt.Sprint(compile("postgresql", attr).Errors); !strings.Contains(got, "check.gcorm:") || !strings.Contains(got, "@@check") {
			t.Errorf("%s: %s", attr, got)
		}
	}
}
