package dbpush

import (
	"fmt"
	"strings"
	"testing"
)

const scoreFn = `function NextScore {
 schema="{{b}}"
 name="next_score"
 parameters=[param("x","integer")]
 returns="integer"
 language="sql"
 body="SELECT coalesce(x, 40) + 2"
}
`

func TestPostgresFunctionDrift(t *testing.T) {
	for _, flags := range []string{"STRICT", "PARALLEL SAFE", "PARALLEL RESTRICTED", "STRICT PARALLEL SAFE"} {
		t.Run(flags, func(t *testing.T) {
			p := openPostgresPushDB(t)
			p.push(scoreFn, false)
			p.exec("ALTER FUNCTION next_score(integer) " + flags)
			opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(scoreFn))}
			if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "ReplaceFunction") {
				t.Fatalf("expected review: %v", err)
			}
			if strings.HasPrefix(flags, "STRICT") {
				p.check("true", "SELECT next_score(NULL) IS NULL")
			}
			opts.DryRun, opts.AllowDestructive = true, true
			if r, err := Push(t.Context(), p.db, opts); err != nil || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "registered definition") {
				t.Fatal(r, err)
			}
			p.push(scoreFn, true)
			p.check("42", "SELECT next_score(NULL)")
			p.requireNoop(scoreFn)
		})
	}
	// No-argument functions have different catalog and snapshot encodings.
	p := openPostgresPushDB(t)
	plain := strings.NewReplacer(`[param("x","integer")]`, "[]", "coalesce(x, 40)", "40").Replace(scoreFn)
	safe := strings.Replace(plain, " body=", " parallel=Safe\n body=", 1)
	p.push(plain, false)
	p.push(safe, false)
	p.push(plain, false)
	p.requireNoop(plain)
}

func TestPostgresFunctionRechecksRows(t *testing.T) {
	const wrapper = `function Wrapper {
 schema="{{b}}"
 name="adjusted"
 parameters=[param("x","integer")]
 returns="integer"
 language="sql"
 dependsOn=[NextScore]
 body="SELECT {{b}}.next_score(x)"
 }
 `
	for _, indirect := range []bool{false, true} {
		p := openPostgresPushDB(t)
		src := scoreFn + `model Sample {
 id Int @id
 score Int?
 @@map("samples")
 @@check(name:"valid_score",expression:"{{b}}.next_score(score) > 50")
 }`
		if indirect {
			src = wrapper + strings.Replace(src, "next_score(score)", "adjusted(score)", 1)
		}
		strict := strings.Replace(src, " body=\"SELECT coalesce", " strict=true\n body=\"SELECT coalesce", 1)
		p.push(strict, false)
		p.exec("INSERT INTO samples VALUES(1,NULL)")
		opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(src)), AllowDestructive: true}
		_, err := Push(t.Context(), p.db, opts)
		requirePGError(t, err, "23514", "valid_score")
		p.check("true", "SELECT next_score(NULL) IS NULL")
		p.check("1", "SELECT count(*) FROM samples WHERE score IS NULL")
		p.requireNoop(strict)
		p.exec("UPDATE samples SET score=51")
		p.push(src, true)
		p.requireNoop(src)
		_, err = p.db.Exec("INSERT INTO samples VALUES(2,NULL)")
		requirePGError(t, err, "23514", "valid_score")
		p.check("true", "SELECT convalidated FROM pg_constraint WHERE conrelid='samples'::regclass AND conname='valid_score'")
		// Parallelism does not affect CHECK results.
		parallel := strings.Replace(src, " body=\"SELECT coalesce", " parallel=Restricted\n body=\"SELECT coalesce", 1)
		if r := p.push(parallel, true); r.ChangeCount != 1 {
			t.Fatal(r.Statements)
		}
	}
}

func scoreDefaults(n int, prefix string) string {
	var b strings.Builder
	b.WriteString(scoreFn + "model Sample {\n id Int @id\n @@map(\"samples\")\n")
	for i := range n {
		fmt.Fprintf(&b, " score%d Int @default(dbgenerated(\"%snext_score(%d)\"))\n", i, prefix, i)
	}
	return b.String() + "}\n"
}

func TestPostgresFunctionDefaults(t *testing.T) {
	p := openPostgresPushDB(t)
	p.db.SetMaxOpenConns(1)
	src := scoreDefaults(10, "{{b}}.")
	p.push(src, false)
	p.exec("SET default_transaction_read_only=on")
	for _, prefix := range []string{"", "{{b}}."} {
		opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(scoreDefaults(10, prefix))), DryRun: true}
		if r, err := Push(t.Context(), p.db, opts); err != nil || !r.Noop {
			t.Fatal(r, err)
		}
	}
	quoted := strings.ReplaceAll(src, "{{b}}.next_score(", `\"{{b}}\".\"next_score\"(`)
	opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(quoted)), DryRun: true, AllowDestructive: true}
	if r, err := Push(t.Context(), p.db, opts); err != nil || !r.Noop {
		t.Fatal(r, err)
	}
	opts.SchemaFS = triggerFS(p.content(strings.Replace(src, "next_score(3)", "next_score(31)", 1)))
	if r, err := Push(t.Context(), p.db, opts); err != nil || r.ChangeCount != 1 {
		t.Fatal(r, err)
	}
	p.exec("SET default_transaction_read_only=off")
	// Several expressions deparse differently. A not-yet-created function in
	// the middle must not cause needless alterations to the other columns.
	cast := strings.ReplaceAll(src, "next_score(", "next_score(0 + ")
	p.push(cast, true)
	p.requireNoop(cast)
	other := strings.NewReplacer("NextScore", "NextValue", "next_score", "next_value", " + 2", " + 3").Replace(scoreFn)
	changed := strings.Replace(cast, "next_score(0 + 4)", "next_value(0 + 4)", 1) + other
	if r := p.push(changed, true); r.ChangeCount != 2 {
		t.Fatal(r.Statements)
	}
	p.requireNoop(changed)
	p.exec("INSERT INTO samples(id) VALUES(1)")
	p.check("7", "SELECT score4 FROM samples")
	p.check("0", "SELECT count(*) FROM pg_class WHERE relnamespace=pg_my_temp_schema() AND relkind='r'")
}

func BenchmarkPostgresFunctionDefaults(b *testing.B) {
	for _, n := range []int{1, 10, 50} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			p := openPostgresPushDB(b)
			src := scoreDefaults(n, "{{b}}.")
			for _, mode := range []string{"qualified", "expression"} {
				if mode == "expression" {
					src = strings.ReplaceAll(src, "next_score(", "next_score(0 + ")
				}
				p.push(src, true)
				opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(src)), DryRun: true}
				b.Run(mode, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if r, err := Push(b.Context(), p.db, opts); err != nil || !r.Noop {
							b.Fatal(r, err)
						}
					}
				})
			}
		})
	}
}
