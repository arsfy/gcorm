package golang

import (
	"bytes"
	"fmt"
	"go/format"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func TestGeneratorFeatureConfig(t *testing.T) {
	const schema = `generator go {
  provider = "gco-go"
  %s
}
model Job {
  id Int @id
}
`
	for _, bad := range []string{
		`features = "crud"`, `features = []`, `features = ["crud","upserts"]`,
		`features = ["crud", "crud"]`, `features = ["crud", 1]`, `features = ["raw"]`,
		`splitClient = "true"`, "splitClient = true\n splitClient = false",
		"features = [\"crud\"]\n features = [\"crud\"]",
	} {
		if r := compiler.CompileFile("invalid.gcorm", []byte(fmt.Sprintf(schema, bad))); !r.HasErrors() {
			t.Errorf("accepted %s", bad)
		}
	}
	gen := func(config string) []*GeneratedFile {
		t.Helper()
		r := compiler.CompileFile("job.gcorm", []byte(fmt.Sprintf(schema, config)))
		if r.HasErrors() {
			t.Fatal(r.Errors)
		}
		files, err := NewGenerator(r.Schema, WithModulePath("example.com/gentest/gen")).Generate()
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	full := gen("")
	explicit := gen(`features = ["crud","bulk","upsert","relations","locking","raw","aggregate","groupBy"]`)
	for _, file := range full {
		if fileContent(t, explicit, file.Path) != string(file.Content) {
			t.Errorf("default changed for %s", file.Path)
		}
	}
	files := gen("features = [\"crud\", \"groupBy\"]\n splitClient = true")
	c := fileContent(t, files, "client/job_actions.go")
	if !strings.Contains(c, "GroupByWhere(") || strings.Contains(c, "AggregateWhere(") {
		t.Fatal("incorrect groupBy profile")
	}
	if strings.Contains(fileContent(t, files, "client/client.go"), "type JobActions struct") {
		t.Error("duplicate actions")
	}
}

func TestGenerationPlan(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features *ir.GeneratorFeatures
		split    bool
	}{
		{"core", &ir.GeneratorFeatures{}, true},
		{"bulk", &ir.GeneratorFeatures{Bulk: true}, false},
		{"aggregate", &ir.GeneratorFeatures{Aggregate: true}, false},
		{"group", &ir.GeneratorFeatures{GroupBy: true}, true},
		{"raw", &ir.GeneratorFeatures{Raw: true}, true},
		{"relations", &ir.GeneratorFeatures{Relations: true}, false},
		{"upsert", &ir.GeneratorFeatures{Upsert: true}, true},
		{"locking", &ir.GeneratorFeatures{Locking: true}, true},
		{"split", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := goldenSchema()
			schema.Generators[0].Features = tc.features
			schema.Generators[0].SplitClient = tc.split
			files, err := NewGenerator(schema, WithModulePath("example.com/gentest/gen")).Generate()
			if err != nil {
				t.Fatal(err)
			}
			var src strings.Builder
			for _, f := range files {
				formatted, err := format.Source(f.Content)
				if err != nil || !bytes.Equal(f.Content, formatted) {
					t.Errorf("%s not formatted: %v", f.Path, err)
				}
				src.Write(f.Content)
			}
			if p := tc.features; p != nil {
				for text, want := range map[string]bool{
					"func (a UserActions) Count(":           true,
					"func (a UserActions) AggregateWhere(":  p.Aggregate,
					"func (a UserActions) ScanGroupCounts(": p.GroupBy,
					"func (a UserActions) UpsertOneExec(":   p.Upsert,
					"func (a UserActions) GroupByWhere(":    p.GroupBy,
					"type UserAggregateOption struct":       p.Aggregate || p.GroupBy,
					"func (a UserActions) BulkCreate(":      p.Bulk,
					"func (a UserActions) UpsertOneIf(":     p.Upsert,
					"func (userIdField) SetExcluded(":       p.Upsert,
					"func (c *Client) mysqlUpsert(":         p.Upsert,
					"func (b UserQueryBuilder) ForUpdate(":  p.Locking,
					"func (b PostQueryBuilder) Include(":    p.Relations,
					"func (c *Client) RawScan(":             p.Raw,
					"func scanRowsToMaps(":                  p.Bulk || p.Raw,
					"type listScanner struct":               p.Raw,
					"func bulkKeyTime(":                     false,
				} {
					if strings.Contains(src.String(), text) != want {
						t.Errorf("presence of %q should be %v", text, want)
					}
				}
			}
			testGeneratedClient(t, schema, coreProfileTest)
		})
	}
}

func TestSplitClientWithListsAndDefaults(t *testing.T) {
	s := throughputBenchSchema()
	s.Generators[0].SplitClient = true
	s.Generators[0].Features = &ir.GeneratorFeatures{Bulk: true}
	testGeneratedClient(t, s, "package client_test\n")
}

const coreProfileTest = `package client_test

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/query"
)

var whereSink query.PostWhereClause
var setSink query.PostSetClause

func TestStaticFields(t *testing.T) {
	if n := testing.AllocsPerRun(100, func() {
		whereSink = query.Post.AuthorId.Equals("abc")
		setSink = query.Post.Title.Set("abc")
	}); n != 0 {
		t.Fatalf("field construction allocated %v times", n)
	}
	if whereSink.Field != "author_id" || whereSink.Operator != "=" || setSink.Field != "title" {
		t.Fatal(whereSink, setSink)
	}
}

func TestCore(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("CREATE TABLE Post(id TEXT PRIMARY KEY,title TEXT,published BOOLEAN,author_id TEXT)"); err != nil {
		t.Fatal(err)
	}
	c := client.New(db, client.WithDialect("sqlite"))
	ctx := t.Context()
	if err = c.Tx(ctx, func(tx *client.Client) error {
		_, e := tx.Post.Create().Set(query.Post.Id.Set("a"), query.Post.Title.Set("abc"), query.Post.Published.Set(true), query.Post.AuthorId.Set("u")).Do(ctx)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	row, err := c.Post.Query().Where(query.Post.Title.Contains("b")).First(ctx)
	if err != nil || row == nil || row.Id != "a" {
		t.Fatalf("read: %#v %v", row, err)
	}
	n, err := c.Post.Count(ctx, query.Post.Id.Equals("a"))
	if err != nil || n != 1 {
		t.Fatalf("count: %v %v", n, err)
	}
}
`

func TestFixedBulkOmitsVariableHelpers(t *testing.T) {
	var src strings.Builder
	for _, f := range sizeFixture(t, 1, 12, nil) {
		src.Write(f.Content)
	}
	if !strings.Contains(src.String(), "func (c *Client) fixedBulk(") {
		t.Fatal("missing fixed-width bulk helper")
	}
	for _, unused := range []string{"func sqliteDefaultInsert(", "func (c *Client) sqliteInsertPrefix(", "func (c *Client) appendBulkVal("} {
		if strings.Contains(src.String(), unused) {
			t.Errorf("unexpected helper %s", unused)
		}
	}
}
