package golang

import (
	"fmt"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
)

// Generate both SQLite insert paths in one client, plus a nullable relationship
// whose lookup keys are dereferenced before indexing the typed include maps.
func TestGeneratedClientWriteGuards(t *testing.T) {
	var schema strings.Builder
	schema.WriteString(`datasource db { provider="postgresql" url="unused" }
model Entry {
  id Int @id
  code String @unique
  value Int
  @@map("guard_entries")
}
model TextKey {
  id String @id
  @@map("text_keys")
}
model Stamp {
  id Int @id
  modified DateTime @updatedAt @unique
  revision DateTime @updatedAt
  groupId Int @map("group_id")
  @@map("guard_stamps")
  @@unique([revision, groupId])
}
model Parent {
  id Int @id
  code String? @unique
  children Child[]
  @@map("parents")
}
model Child {
  id Int @id
  parentCode String? @map("parent_code")
  parent Parent? @relation(fields:[parentCode],references:[code])
  @@map("children")
}
`)
	for _, width := range []int{64, 65} {
		fmt.Fprintf(&schema, "model Wide%d {\n id Int @id\n modified DateTime @updatedAt\n", width)
		for i := 2; i < width; i++ {
			fmt.Fprintf(&schema, " v%d Int @default(9)\n", i)
		}
		fmt.Fprintf(&schema, " @@map(\"wide%d\")\n}\n", width)
	}
	schema.WriteString("model WideDefaults {\n id Int @id @default(autoincrement())\n")
	for i := range 64 {
		fmt.Fprintf(&schema, " v%d Int @default(9)\n", i)
	}
	schema.WriteString("}\n")
	result := compiler.CompileFile("guards.gcorm", []byte(schema.String()))
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	testGeneratedClient(t, result.Schema, generatedGuardTests)
}

const generatedGuardTests = `package client_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/query"
)

func TestWriteGuards(t *testing.T) {
	for _, tc := range []struct{ dialect, driver, url, timestamp string }{
		{"sqlite", "sqlite", ":memory:", "text"},
		{"postgresql", "pgx", os.Getenv("GCO_TEST_POSTGRES_URL"), "timestamptz"},
		{"mysql", "mysql", os.Getenv("GCO_TEST_MYSQL_DSN"), "datetime(3)"},
	} {
		if tc.url == "" {
			continue
		}
		t.Run(tc.dialect, func(t *testing.T) {
			db, err := sql.Open(tc.driver, tc.url)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1) // temporary tables belong to this connection
			c := client.New(db, client.WithDialect(tc.dialect))
			checkSingleWrite(t, c, tc.dialect)
			checkBulkTimes(t, c, tc.timestamp)
			if tc.dialect == "postgresql" {
				checkDeferredPrimaryKey(t, c)
			}
			if tc.dialect == "sqlite" {
				checkTextKey(t, c)
				limited:=client.New(db,client.WithDialect("sqlite"),client.WithSQLiteMaxBindParams(2))
				v:=12
				for _,run:=range []func() (int64,error){
					func()(int64,error){return limited.Wide64.BulkCreate([]query.Wide64CreateInput{{Id:10},{Id:11,V63:&v}}).Do(t.Context())},
					func()(int64,error){return limited.Wide65.BulkCreate([]query.Wide65CreateInput{{Id:10},{Id:11,V64:&v}}).Do(t.Context())},
				}{
					if n,err:=run();n!=0||err==nil||!strings.Contains(err.Error(),"bind parameter"){t.Fatalf("width: n=%d err=%v",n,err)}
				}
				checkWide(t, c)
				checkOptionalInclude(t, c)
			}
		})
	}
}

func checkSingleWrite(t *testing.T, c *client.Client, dialect string) {
	t.Helper()
	ctx := t.Context()
	col, values := "text unique deferrable initially deferred", "(1,'a',0),(2,'a',0)"
	where := query.Entry.Code.Equals("a")
	switch dialect {
	case "sqlite":
		col, values = "text collate nocase", "(1,'a',0),(2,'A',0)"
	case "mysql":
		col, values = "varchar(20) unique", "(1,'1',0),(2,'01',0)"
		// Numeric comparison coerces both distinct string keys to 1.
		where = query.EntryWhereClause{Field: "code", Operator: "=", Value: 1}
	}
	exec(t, c, "CREATE TEMPORARY TABLE guard_entries(id integer primary key, code "+col+", value integer)")
	if dialect == "sqlite" {
		exec(t, c, "CREATE UNIQUE INDEX by_code ON guard_entries(code COLLATE BINARY)")
	}
	for _, op := range []string{"update", "delete"} {
		err := c.Tx(ctx, func(tx *client.Client) error {
			if _, err := tx.RawExec(ctx, "INSERT INTO guard_entries VALUES "+values); err != nil {
				return err
			}
			var err error
			if op == "update" {
				_, err = tx.Entry.UpdateOne(ctx, where, query.Entry.Value.Set(1))
			} else {
				_, err = tx.Entry.DeleteOne(ctx, where)
			}
			if err != nil {
				return err
			}
			unchanged, err := tx.Entry.Count(ctx, query.Entry.Value.Equals(0))
			if err != nil || unchanged != 1 {
				return fmt.Errorf("%s left %d unchanged rows, want 1 (err=%v)", op, unchanged, err)
			}
			// Clear both rows before PostgreSQL checks the deferred constraint.
			_, err = tx.RawExec(ctx, "DELETE FROM guard_entries")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	f := query.Entry
	exec(t, c, "INSERT INTO guard_entries VALUES (1,'a',0),(2,'b',0)")
	rejected := func(n int64, err error) {
		t.Helper()
		if err == nil || n != 0 {
			t.Fatalf("unsafe batch write affected %d rows, err=%v", n, err)
		}
	}
	rejected(c.Entry.UpdateMany(ctx, nil, f.Value.Set(9)))
	rejected(c.Entry.DeleteMany(ctx))
	if n,err:=c.Entry.DeleteMany(ctx,query.EntryWhereClause{}); n!=0||err==nil||!strings.Contains(err.Error(),"AllowAll()"){t.Fatalf("zero predicate: %d, %v",n,err)}
	rejected(c.Entry.Update().Set(f.Value.Set(9)).DoMany(ctx))
	rejected(c.Entry.Delete().Where([]query.EntryWhereClause{}...).DoMany(ctx))
	rejected(c.Entry.DeleteMany(ctx, f.OR(f.Id.Equals(1), f.AND())))
	rejected(c.Entry.DeleteMany(ctx, f.Id.NotIn()))
	rejected(c.Entry.DeleteMany(ctx, f.NOT(f.OR())))
	rejected(c.Entry.DeleteMany(ctx, f.AllowAll(), f.Id.Equals(1)))
	if n, err := c.Entry.Count(ctx, f.Value.Equals(0)); err != nil || n != 2 {
		t.Fatalf("unchanged rows = %d, err=%v", n, err)
	}
	if n, err := c.Entry.UpdateMany(ctx, f.Where(f.AllowAll()), f.Value.Set(9)); err != nil || n != 2 {
		t.Fatalf("explicit update all affected %d, err=%v", n, err)
	}
	if n, err := c.Entry.Delete().Where(f.AllowAll()).DoMany(ctx); err != nil || n != 2 {
		t.Fatalf("explicit delete all affected %d, err=%v", n, err)
	}
}

func checkDeferredPrimaryKey(t *testing.T, c *client.Client) {
	t.Helper()
	ctx := t.Context()
	exec(t, c, "DROP TABLE pg_temp.guard_entries")
	exec(t, c, "CREATE TEMPORARY TABLE guard_entries(id integer primary key deferrable initially deferred, code text unique, value integer)")
	err := c.Tx(ctx, func(tx *client.Client) error {
		if _, err := tx.RawExec(ctx, "INSERT INTO guard_entries VALUES (1,'a',0),(1,'b',0)"); err != nil {
			return err
		}
		_, err := tx.Entry.DeleteOne(ctx, query.Entry.Code.Equals("a"))
		return err
	})
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "21000" {
		t.Fatalf("ambiguous primary key must fail with cardinality violation: %v", err)
	}
}

func checkTextKey(t *testing.T, c *client.Client) {
	t.Helper()
	exec(t, c, "CREATE TABLE text_keys(id text collate nocase, primary key(id collate binary))")
	exec(t, c, "INSERT INTO text_keys VALUES ('a'),('A')")
	if _, err := c.TextKey.DeleteOne(t.Context(), query.TextKey.Id.Equals("a")); err != nil {
		t.Fatal(err)
	}
	if n, err := c.TextKey.Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("remaining text keys: %d, %v", n, err)
	}
}

func exec(t *testing.T, c *client.Client, sql string) {
	t.Helper()
	if _, err := c.RawExec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func checkBulkTimes(t *testing.T, c *client.Client, typ string) {
	t.Helper()
	ctx := t.Context()
	exec(t, c, "CREATE TEMPORARY TABLE guard_stamps(id integer primary key, modified "+typ+" unique, revision "+typ+", group_id integer, unique(revision,group_id))")
	explicit := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	data := []query.StampCreateInput{{Id: 1}, {Id: 2}, {Id: 3}, {Id: 4, Modified: &explicit}}
	n, err := c.Stamp.BulkCreate(data).BatchSize(2).OnConflictDoNothing().Do(ctx)
	if err != nil || n != 4 {
		t.Fatalf("bulk key timestamps: affected %d, err=%v", n, err)
	}
	stamp, err := c.Stamp.FindUnique(ctx, query.Stamp.Id.Equals(4))
	if err != nil || !stamp.Modified.Equal(explicit) || data[0].Modified != nil {
		t.Fatalf("explicit timestamp or original input changed: %+v, %v", stamp, err)
	}
}

func checkWide(t *testing.T, c *client.Client) {
	t.Helper()
	for _, width := range []int{64, 65} {
		var ddl strings.Builder
		fmt.Fprintf(&ddl, "CREATE TABLE wide%d(id integer primary key, modified text", width)
		for i := 2; i < width; i++ {
			fmt.Fprintf(&ddl, ", v%d integer default 9", i)
		}
		exec(t, c, ddl.String()+")")
	}
	v := 12
	a, err := c.Wide64.BulkCreate([]query.Wide64CreateInput{{Id: 1}, {Id: 2, V63: &v}}).DoReturning(t.Context())
	if err != nil || len(a) != 2 || a[0].V63 != 9 || a[1].V63 != 12 || a[0].Modified.IsZero() {
		t.Fatalf("64 columns: %+v, %v", a, err)
	}
	b, err := c.Wide65.BulkCreate([]query.Wide65CreateInput{{Id: 1}, {Id: 2, V64: &v}}).DoReturning(t.Context())
	if err != nil || len(b) != 2 || b[0].V64 != 9 || b[1].V64 != 12 || b[0].Modified.IsZero() {
		t.Fatalf("65 columns: %+v, %v", b, err)
	}
	var ddl strings.Builder
	ddl.WriteString("CREATE TABLE WideDefaults(id INTEGER PRIMARY KEY")
	for i := range 64 {
		fmt.Fprintf(&ddl, ", v%d INTEGER DEFAULT 9", i)
	}
	exec(t, c, ddl.String()+", UNIQUE(v0))")
	batch := c.WideDefaults.BulkCreate([]query.WideDefaultsCreateInput{{}, {}})
	if n, err := batch.OnConflictDoNothing(query.WideDefaultsV0Column).Do(t.Context()); err != nil || n != 1 {
		t.Fatal("wide default target", n, err)
	}
	if _, err := batch.OnConflictDoNothing(query.WideDefaultsIdColumn).DoReturning(t.Context()); err == nil {
		t.Fatal("wide default insert ignored a conflict on v0")
	}
}

func checkOptionalInclude(t *testing.T, c *client.Client) {
	t.Helper()
	exec(t, c, "CREATE TABLE parents(id integer primary key, code text unique)")
	exec(t, c, "CREATE TABLE children(id integer primary key, parent_code text)")
	exec(t, c, "INSERT INTO parents VALUES (1,NULL),(2,'key')")
	exec(t, c, "INSERT INTO children VALUES (1,NULL),(2,'key')")
	children, err := c.Child.Query().OrderBy(query.Child.Id.Asc()).Include(query.Child.Parent.Fetch()).Do(t.Context())
	if err != nil || len(children) != 2 || children[0].Parent != nil || children[1].Parent == nil || children[1].Parent.Id != 2 {
		t.Fatalf("optional parent: %+v, %v", children, err)
	}
	parents, err := c.Parent.Query().OrderBy(query.Parent.Id.Asc()).Include(query.Parent.Children.Fetch()).Do(t.Context())
	if err != nil || len(parents) != 2 || len(parents[0].Children) != 0 || len(parents[1].Children) != 1 || parents[1].Children[0].Id != 2 {
		t.Fatalf("optional children: %+v, %v", parents, err)
	}
}
`
