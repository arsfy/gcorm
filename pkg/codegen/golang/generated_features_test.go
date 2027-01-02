package golang

import (
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// TestGeneratedClientFeatureSQLShapes checks the SQL the generated client emits
// for @@schema, defaults/cuid, bulk batching, single-row writes, upserts,
// where validation, list encoding, aggregates, savepoints and error hooks.
func TestGeneratedClientFeatureSQLShapes(t *testing.T) {
	schema := featureSchema("postgresql")
	schema.Models = append(schema.Models, &ir.Model{
		Name: "Metric",
		Fields: []*ir.Field{
			{Name: "id", Type: ir.FieldKindScalar, ScalarType: "Int", IsID: true},
			{Name: "code", Type: ir.FieldKindScalar, ScalarType: "SmallInt", IsOptional: true, IsUnique: true},
			{Name: "slot", Type: ir.FieldKindScalar, ScalarType: "SmallInt", IsOptional: true},
			{Name: "value", Type: ir.FieldKindScalar, ScalarType: "Int"},
		},
		PrimaryKey:        &ir.PrimaryKey{Fields: []string{"id"}},
		UniqueConstraints: []*ir.UniqueConstraint{{Fields: []string{"id", "slot"}}},
	})
	schema.Models[0].Indexes = []*ir.Index{
		{IsUnique: true, Fields: []string{"nickname"}, Where: "nickname IS NOT NULL"},
		{IsUnique: true, Fields: []string{"email"}, Columns: []ir.IndexColumn{{Expression: "lower(email)"}}},
		// A global key independently covers these same fields in reverse order.
		{IsUnique: true, Fields: []string{"email", "tenant"}, Where: "nickname IS NOT NULL"},
	}
	testGeneratedClientFiles(t, schema, map[string]string{
		"capture_driver_test.go":      featureCaptureDriverSource,
		"feature_shapes_test.go":      featureShapesTestSource,
		"list_codec_internal_test.go": listCodecInternalTestSource,
	})
}

// TestGeneratedClientSQLiteRuntime runs the generated client against a real
// SQLite database (modernc.org/sqlite).
func TestGeneratedClientSQLiteRuntime(t *testing.T) {
	testGeneratedClientFiles(t, featureSchema("sqlite"), map[string]string{
		"sqlite_runtime_test.go": sqliteRuntimeTestSource,
	})
}

// TestGeneratedClientEmptySchemaCompiles checks the model-less client (which
// still carries Tx/savepoint support) builds.
func TestGeneratedClientEmptySchemaCompiles(t *testing.T) {
	testGeneratedClientFiles(t, &ir.Schema{}, map[string]string{"empty_test.go": "package client_test\n"})
}

// TestGeneratedClientPostgresRuntime runs the generated client against the
// PostgreSQL database in GCO_TEST_POSTGRES_URL (skipped when unset). It drops
// and recreates the audit schema, the Role type and the public accounts/events
// tables in that database.
func TestGeneratedClientPostgresRuntime(t *testing.T) {
	raw := os.Getenv("GCO_TEST_POSTGRES_URL")
	if raw == "" {
		raw = os.Getenv("GCORM_TEST_POSTGRES_URL")
	}
	if raw == "" {
		t.Skip("GCO_TEST_POSTGRES_URL not set")
	}
	t.Setenv("GCO_TEST_POSTGRES_URL", raw)
	schema := featureSchema("postgresql")
	schema.Models = append(schema.Models, &ir.Model{
		Name: "Rollup", DBName: "excluded", Schema: "audit",
		Fields: []*ir.Field{
			{Name: "id", DBName: "key_id", Type: ir.FieldKindScalar, ScalarType: "Int", IsID: true},
			{Name: "value", DBName: "stored_value", Type: ir.FieldKindScalar, ScalarType: "Int"},
		},
		PrimaryKey: &ir.PrimaryKey{Fields: []string{"id"}},
	})
	testGeneratedClientFiles(t, schema, map[string]string{
		"postgres_runtime_test.go": postgresRuntimeTestSource,
	})
}

const featureCaptureDriverSource = `package client_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"strings"
)

type capturedStmt struct {
	query string
	args  []driver.Value
}

var capture struct {
	sync.Mutex
	stmts []capturedStmt
}

var errCaptureFail = errors.New("capture: forced failure")

func resetCapture() {
	capture.Lock()
	capture.stmts = nil
	capture.Unlock()
}

func captured() []capturedStmt {
	capture.Lock()
	defer capture.Unlock()
	return append([]capturedStmt(nil), capture.stmts...)
}

func record(queryText string, args []driver.NamedValue) bool {
	values := make([]driver.Value, len(args))
	fail := strings.Contains(queryText, "FAIL")
	for i, arg := range args {
		values[i] = arg.Value
		if arg.Value == "FAIL" {
			fail = true
		}
	}
	capture.Lock()
	capture.stmts = append(capture.stmts, capturedStmt{query: queryText, args: values})
	capture.Unlock()
	return fail
}

type featureDriver struct{}

func (featureDriver) Open(name string) (driver.Conn, error) {
	return featureConn{failRollback: name == "rollback"}, nil
}

type featureConn struct{ failRollback bool }

func (featureConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare not supported") }
func (featureConn) Close() error                        { return nil }
func (featureConn) Begin() (driver.Tx, error)           { return featureTx{}, nil }

func (featureConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return featureTx{}, nil
}

func (featureConn) QueryContext(ctx context.Context, queryText string, args []driver.NamedValue) (driver.Rows, error) {
	if record(queryText, args) {
		return nil, errCaptureFail
	}
	return &emptyRows{}, nil
}

func (c featureConn) ExecContext(ctx context.Context, queryText string, args []driver.NamedValue) (driver.Result, error) {
	if record(queryText, args) || c.failRollback && strings.HasPrefix(queryText, "ROLLBACK TO SAVEPOINT") {
		return nil, errCaptureFail
	}
	return driver.RowsAffected(1), nil
}

type featureTx struct{}

func (featureTx) Commit() error   { return nil }
func (featureTx) Rollback() error { return nil }

type emptyRows struct{}

func (*emptyRows) Columns() []string              { return nil }
func (*emptyRows) Close() error                   { return nil }
func (*emptyRows) Next(dest []driver.Value) error { return io.EOF }

func init() {
	sql.Register("capture_features", featureDriver{})
}
`

const featureShapesTestSource = `package client_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"example.com/gentest/gen/client"
	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

func openFeatureClient(t *testing.T, dialect string, opts ...client.Option) *client.Client {
	t.Helper()
	db, err := sql.Open("capture_features", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	resetCapture()
	return client.New(db, append([]client.Option{client.WithDialect(dialect)}, opts...)...)
}

func assertCUID(t *testing.T, v driver.Value) string {
	t.Helper()
	s, ok := v.(string)
	if !ok || len(s) != 25 || s[0] != 'c' {
		t.Fatalf("expected a 25-char cuid, got %#v", v)
	}
	return s
}

func TestEnumConstantsUseDBValues(t *testing.T) {
	if model.RoleADMIN != "admin" || model.RoleUSER != "USER" {
		t.Fatalf("enum constants = %q, %q; want @map value admin and USER", model.RoleADMIN, model.RoleUSER)
	}
}

func TestCreateInputShape(t *testing.T) {
	typ := reflect.TypeFor[query.AccountCreateInput]()
	if _, ok := typ.FieldByName("Slug"); ok {
		t.Fatal("generated column Slug must not be part of AccountCreateInput")
	}
	for name, want := range map[string]string{
		"Id": "*int", "Code": "string", "Uid": "*string", "Role": "*model.Role",
		"Tags": "[]string", "Balance": "*string", "CreatedAt": "*time.Time", "Nickname": "*string", "Note": "*string",
	} {
		f, ok := typ.FieldByName(name)
		if !ok || f.Type.String() != want {
			t.Errorf("AccountCreateInput.%s type = %v, want %s", name, f.Type, want)
		}
	}
	if _, ok := reflect.TypeFor[model.Account]().FieldByName("Slug"); !ok {
		t.Fatal("model.Account should still expose the generated Slug column")
	}
}

func TestSchemaQualificationIsPostgresOnly(t *testing.T) {
	for dialect, want := range map[string]string{
		"postgresql": "SELECT COUNT(*) FROM \"audit\".\"accounts\"",
		"sqlite":     "SELECT COUNT(*) FROM \"accounts\"",
		"mysql":      "SELECT COUNT(*) FROM \x60accounts\x60",
	} {
		c := openFeatureClient(t, dialect)
		if _, err := c.Account.Count(context.Background()); err == nil {
			t.Fatalf("%s: Count on empty capture rows should fail with no rows", dialect)
		}
		if got := captured()[0].query; got != want {
			t.Errorf("%s: query = %q, want %q", dialect, got, want)
		}
	}
}

func TestBulkCreateUsesDefaultForOmittedFields(t *testing.T) {
	user := model.RoleUSER
	data := []query.AccountCreateInput{
		{Tenant: "t1", Email: "a@x"},
		{Tenant: "t1", Email: "b@x", Role: &user, Tags: []string{"x"}},
	}

	t.Run("postgresql", func(t *testing.T) {
		c := openFeatureClient(t, "postgresql")
		if _, err := c.Account.BulkCreate(data).Do(context.Background()); err != nil {
			t.Fatal(err)
		}
		stmts := captured()
		if len(stmts) != 1 {
			t.Fatalf("statements = %d, want 1", len(stmts))
		}
		want := "INSERT INTO \"audit\".\"accounts\" (\"id\", \"code\", \"uid\", \"tenant\", \"email\", \"role\", \"roles\", \"tags\", \"scores\", \"balance\", \"created_at\", \"nickname\", \"note\") VALUES " +
			"(DEFAULT, $1, DEFAULT, $2, $3, DEFAULT, $4, $5, $6, DEFAULT, DEFAULT, DEFAULT, $7), " +
			"(DEFAULT, $8, DEFAULT, $9, $10, $11, $12, $13, $14, DEFAULT, DEFAULT, DEFAULT, $15)"
		if stmts[0].query != want {
			t.Fatalf("query = %q\nwant    %q", stmts[0].query, want)
		}
		args := stmts[0].args
		if assertCUID(t, args[0]) == assertCUID(t, args[7]) {
			t.Fatal("generated cuids must differ")
		}
		wantRest := []driver.Value{"t1", "a@x", "{}", "{}", "{}", nil, "t1", "b@x", "USER", "{}", "{\"x\"}", "{}", nil}
		gotRest := append(append([]driver.Value(nil), args[1:7]...), args[8:]...)
		if !reflect.DeepEqual(gotRest, wantRest) {
			t.Fatalf("args = %#v, want %#v", gotRest, wantRest)
		}
	})

	t.Run("mysql", func(t *testing.T) {
		c := openFeatureClient(t, "mysql")
		if _, err := c.Account.BulkCreate(data).Do(context.Background()); err != nil {
			t.Fatal(err)
		}
		stmts := captured()
		want := "INSERT INTO \x60accounts\x60 (\x60id\x60, \x60code\x60, \x60uid\x60, \x60tenant\x60, \x60email\x60, \x60role\x60, \x60roles\x60, \x60tags\x60, \x60scores\x60, \x60balance\x60, \x60created_at\x60, \x60nickname\x60, \x60note\x60) VALUES " +
			"(DEFAULT, ?, DEFAULT, ?, ?, DEFAULT, ?, ?, ?, DEFAULT, DEFAULT, DEFAULT, ?), " +
			"(DEFAULT, ?, DEFAULT, ?, ?, ?, ?, ?, ?, DEFAULT, DEFAULT, DEFAULT, ?)"
		if len(stmts) != 1 || stmts[0].query != want {
			t.Fatalf("statements = %#v\nwant query %q", stmts, want)
		}
		if got := stmts[0].args[12]; got != "[\"x\"]" {
			t.Fatalf("mysql list arg = %#v, want JSON array", got)
		}
	})

	t.Run("sqlite groups rows by provided columns", func(t *testing.T) {
		c := openFeatureClient(t, "sqlite")
		// Consecutive rows with the same provided columns share a statement;
		// input order is preserved.
		rows := []query.AccountCreateInput{data[0], {Tenant: "t2", Email: "c@x"}, data[1]}
		if _, err := c.Account.BulkCreate(rows).Do(context.Background()); err != nil {
			t.Fatal(err)
		}
		stmts := captured()
		if len(stmts) != 2 {
			t.Fatalf("statements = %d, want 2: %#v", len(stmts), stmts)
		}
		want0 := "INSERT INTO \"accounts\" (\"code\", \"tenant\", \"email\", \"roles\", \"tags\", \"scores\", \"note\") VALUES (?, ?, ?, ?, ?, ?, ?), (?, ?, ?, ?, ?, ?, ?)"
		want1 := "INSERT INTO \"accounts\" (\"code\", \"tenant\", \"email\", \"role\", \"roles\", \"tags\", \"scores\", \"note\") VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
		if stmts[0].query != want0 || stmts[1].query != want1 {
			t.Fatalf("queries:\n%q\n%q\nwant:\n%q\n%q", stmts[0].query, stmts[1].query, want0, want1)
		}
		if stmts[0].args[2] != "a@x" || stmts[0].args[9] != "c@x" || stmts[1].args[3] != "USER" {
			t.Fatalf("unexpected sqlite args: %#v / %#v", stmts[0].args, stmts[1].args)
		}
	})
}

func TestFixedBulkTailAndConflict(t *testing.T) {
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		t.Run(dialect, func(t *testing.T) {
			c := openFeatureClient(t, dialect)
			events := make([]query.EventCreateInput, 5)
			for i := range events {
				events[i] = query.EventCreateInput{Name: fmt.Sprintf("event-%d", i), N: i}
			}
			original := c.Event.BulkCreate(events)
			batch := original.BatchSize(2).OnConflictDoNothing()
			events[0].Name = "changed"
			if _, err := batch.Do(t.Context()); err != nil {
				t.Fatal(err)
			}
			stmts := captured()
			if len(stmts) != 3 || stmts[0].query != stmts[1].query {
				t.Fatal(stmts)
			}
			full, tail := "(?, ?), (?, ?)", "(?, ?)"
			suffix := " ON CONFLICT DO NOTHING"
			if dialect == "postgresql" {
				full, tail = "($1, $2), ($3, $4)", "($1, $2)"
			} else if dialect == "mysql" {
				suffix = " ON DUPLICATE KEY UPDATE \x60name\x60 = \x60name\x60"
			}
			if !strings.HasSuffix(stmts[0].query, full+suffix) || !strings.HasSuffix(stmts[2].query, " VALUES "+tail+suffix) {
				t.Fatal(stmts)
			}
			for i := 0; i < 5; i++ {
				args := stmts[i/2].args
				if args[2*(i%2)] != fmt.Sprintf("event-%d", i) || args[2*(i%2)+1] != int64(i) {
					t.Fatal(stmts)
				}
			}
			resetCapture()
			if _, err := original.Do(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := captured(); len(got) != 1 || len(got[0].args) != 10 || strings.Contains(got[0].query, suffix) {
				t.Fatal(got)
			}
		})
	}
}

func TestSQLiteBindLimit(t *testing.T) {
	small:=openFeatureClient(t,"sqlite",client.WithSQLiteMaxBindParams(1))
	if _,err:=small.Event.BulkCreate(make([]query.EventCreateInput,1)).Do(t.Context());err==nil||!strings.Contains(err.Error(),"bind parameter")||len(captured())!=0{t.Fatal(err,captured())}
	c := openFeatureClient(t, "sqlite", client.WithSQLiteMaxBindParams(999))
	err := c.Tx(t.Context(), func(tx *client.Client) error {
		_,err:=tx.Event.BulkCreate(make([]query.EventCreateInput, 500)).Do(t.Context())
		return err
	})
	got:=captured()
	if err!=nil || len(got)!=2 || len(got[0].args)!=998 || len(got[1].args)!=2 {
		t.Fatalf("SQLite batch limit: %d statements, err=%v",len(got),err)
	}
}

func TestBulkCreateBatchesRespectBindParameterLimit(t *testing.T) {
	events := make([]query.EventCreateInput, 40000)
	for i := range events {
		events[i] = query.EventCreateInput{Name: "e", N: i}
	}
	tests := []struct {
		dialect   string
		batchSize int
		wantRows  []int
	}{
		{"postgresql", 0, []int{32767, 7233}},
		{"postgresql", 1000000, []int{32767, 7233}},
		{"postgresql", 15000, []int{15000, 15000, 10000}},
		{"mysql", 0, []int{32767, 7233}},
		{"sqlite", 0, []int{16383, 16383, 7234}},
		{"sqlite", 1000000, []int{16383, 16383, 7234}},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/%d", tt.dialect, tt.batchSize), func(t *testing.T) {
			c := openFeatureClient(t, tt.dialect)
			n, err := c.Event.BulkCreate(events).BatchSize(tt.batchSize).Do(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			stmts := captured()
			if n != int64(len(stmts)) || len(stmts) != len(tt.wantRows) {
				t.Fatalf("statements = %d (affected %d), want %d", len(stmts), n, len(tt.wantRows))
			}
			for i, stmt := range stmts {
				if len(stmt.args) != 2*tt.wantRows[i] {
					t.Fatalf("statement %d has %d args, want %d", i, len(stmt.args), 2*tt.wantRows[i])
				}
			}
		})
	}
}

func TestUpdateOneDeleteOneLimitToSingleRow(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		dialect    string
		run        func(c *client.Client) error
		wantPrefix string
	}{
		{"postgresql", func(c *client.Client) error {
			_, err := c.Account.UpdateOne(ctx, query.Account.Tenant.Equals("t1"), query.Account.Note.Set("n"))
			return err
		}, "UPDATE \"audit\".\"accounts\" SET \"note\" = $1 WHERE (\"id\") = (SELECT \"id\" FROM \"audit\".\"accounts\" WHERE \"tenant\" = $2 LIMIT 1 FOR UPDATE) RETURNING \"id\","},
		{"postgresql", func(c *client.Client) error {
			_, err := c.Event.UpdateOne(ctx, query.Event.Name.Equals("dup"), query.Event.N.Set(9))
			return err
		}, "UPDATE \"events\" SET \"n\" = $1 WHERE (tableoid, ctid) = (SELECT tableoid, ctid FROM \"events\" WHERE \"name\" = $2 LIMIT 1 FOR UPDATE) RETURNING \"name\", \"n\""},
		{"postgresql", func(c *client.Client) error {
			_, err := c.Account.DeleteOne(ctx, query.Account.Tenant.Equals("t1"))
			return err
		}, "DELETE FROM \"audit\".\"accounts\" WHERE (\"id\") = (SELECT \"id\" FROM \"audit\".\"accounts\" WHERE \"tenant\" = $1 LIMIT 1 FOR UPDATE) RETURNING \"id\","},
		{"postgresql", func(c *client.Client) error {
			_, err := c.Event.DeleteOne(ctx, query.Event.Name.Equals("dup"))
			return err
		}, "DELETE FROM \"events\" WHERE (tableoid, ctid) = (SELECT tableoid, ctid FROM \"events\" WHERE \"name\" = $1 LIMIT 1 FOR UPDATE) RETURNING \"name\", \"n\""},
		{"mysql", func(c *client.Client) error {
			_, err := c.Account.UpdateOne(ctx, query.Account.Tenant.Equals("t1"), query.Account.Note.Set("n"))
			return err
		}, "UPDATE \x60accounts\x60 SET \x60note\x60 = ? WHERE \x60tenant\x60 = ? LIMIT 1"},
		{"mysql", func(c *client.Client) error {
			_, err := c.Account.DeleteOne(ctx, query.Account.Tenant.Equals("t1"))
			return err
		}, "DELETE FROM \x60accounts\x60 WHERE \x60tenant\x60 = ? LIMIT 1"},
		{"sqlite", func(c *client.Client) error {
			_, err := c.Account.UpdateOne(ctx, query.Account.Tenant.Equals("t1"), query.Account.Note.Set("n"))
			return err
		}, "UPDATE \"accounts\" SET \"note\" = ? WHERE (\"id\") = (SELECT \"id\" FROM \"accounts\" WHERE \"tenant\" = ? LIMIT 1) RETURNING \"id\","},
		{"sqlite", func(c *client.Client) error {
			_, err := c.Event.DeleteOne(ctx, query.Event.Name.Equals("dup"))
			return err
		}, "DELETE FROM \"events\" WHERE (rowid) = (SELECT rowid FROM \"events\" WHERE \"name\" = ? LIMIT 1) RETURNING \"name\", \"n\""},
		// A PostgreSQL unique key can be deferred. Always lock just one target.
		{"postgresql", func(c *client.Client) error {
			_, err := c.Account.UpdateOne(ctx, query.Account.Id.Equals(7), query.Account.Note.Set("n"))
			return err
		}, "UPDATE \"audit\".\"accounts\" SET \"note\" = $1 WHERE (\"id\") = (SELECT \"id\" FROM \"audit\".\"accounts\" WHERE \"id\" = $2 LIMIT 1 FOR UPDATE) RETURNING \"id\","},
		{"postgresql", func(c *client.Client) error {
			_, err := c.Account.DeleteOne(ctx, query.Account.Code.Equals("c1"))
			return err
		}, "DELETE FROM \"audit\".\"accounts\" WHERE (\"id\") = (SELECT \"id\" FROM \"audit\".\"accounts\" WHERE \"code\" = $1 LIMIT 1 FOR UPDATE) RETURNING \"id\","},
		{"sqlite", func(c *client.Client) error {
			_, err := c.Account.UpdateOne(ctx, query.Account.Id.Equals(7), query.Account.Note.Set("n"))
			return err
		}, "UPDATE \"accounts\" SET \"note\" = ? WHERE \"id\" = ? RETURNING \"id\","},
		// Partial unique indexes also use the single-row guard.
		{"postgresql", func(c *client.Client) error {
			nick := "a"
			_, err := c.Account.UpdateOne(ctx, query.Account.Nickname.Equals(&nick), query.Account.Note.Set("n"))
			return err
		}, "UPDATE \"audit\".\"accounts\" SET \"note\" = $1 WHERE (\"id\") = (SELECT \"id\" FROM \"audit\".\"accounts\" WHERE \"nickname\" = $2 LIMIT 1 FOR UPDATE) RETURNING \"id\","},
	}
	for _, tt := range tests {
		c := openFeatureClient(t, tt.dialect)
		if err := tt.run(c); err != nil {
			t.Fatalf("%s: %v", tt.dialect, err)
		}
		stmts := captured()
		if len(stmts) != 1 || !strings.HasPrefix(stmts[0].query, tt.wantPrefix) {
			t.Fatalf("%s: statements = %#v\nwant prefix %q", tt.dialect, stmts, tt.wantPrefix)
		}
		if tt.dialect == "mysql" && stmts[0].query != tt.wantPrefix {
			t.Fatalf("%s: query = %q, want %q", tt.dialect, stmts[0].query, tt.wantPrefix)
		}
	}
}

func TestUpsertNilKey(t *testing.T) {
	for _, dialect := range []string{"postgresql", "sqlite", "mysql"} {
		c := openFeatureClient(t, dialect)
		key := query.AccountWhereClause{Field: "code", Operator: "=", Value: []byte(nil)}
		create := []query.AccountSetClause{{Field: "code", Value: []byte(nil)}}
		_, ok, err := c.Account.UpsertOneIf(context.Background(), key, create,
			[]query.AccountSetClause{query.Account.Note.Set("changed")}, query.Account.Note.IsNull())
		if err == nil || ok || len(captured()) != 0 {
			t.Fatalf("%s accepted a typed nil key: %v", dialect, err)
		}
		if n, err := c.Account.UpsertOneExec(t.Context(), key, create, nil); err == nil || n != 0 || len(captured()) != 0 {
			t.Fatalf("%s UpsertOneExec accepted a typed nil key: %v", dialect, err)
		}
	}
}

func TestConditionalSQL(t *testing.T) {
	ctx := t.Context()
	for _, dialect := range []string{"postgresql", "sqlite"} {
		c := openFeatureClient(t, dialect)
		f := query.Account
		row, applied, err := c.Account.UpsertOneIf(ctx, f.Code.Equals("a"),
			[]query.AccountSetClause{f.Code.Set("a"), f.Email.Set("mail")},
			[]query.AccountSetClause{f.Email.SetExcluded(), f.Tenant.Set("tenant")},
			f.AND(f.Note.IsNull(), f.Tenant.Equals("previous")))
		if err != nil || applied || row != nil {
			t.Fatal(row, applied, err)
		}
		stmts := captured()
		want := "DO UPDATE SET \"email\" = EXCLUDED.\"email\", \"tenant\" = $3 WHERE (gco_target.\"note\" IS NULL AND gco_target.\"tenant\" = $4) RETURNING"
		if dialect == "sqlite" {
			want = strings.NewReplacer("$3", "?", "$4", "?").Replace(want)
		}
		if len(stmts) != 1 || !strings.Contains(stmts[0].query, want) || !reflect.DeepEqual(stmts[0].args, []driver.Value{"a", "mail", "tenant", "previous"}) {
			t.Fatalf("unexpected SQL: %#v", stmts)
		}
	}
	for _, dialect := range []string{"postgresql", "mysql"} {
		c := openFeatureClient(t, dialect)
		err := c.Tx(ctx, func(tx *client.Client) error {
			_, err := tx.Account.Query().Take(5).ForUpdate(query.SkipLocked).Do(ctx)
			return err
		})
		stmts := captured()
		if err != nil || len(stmts) != 1 || !strings.HasSuffix(stmts[0].query, " LIMIT 5 FOR UPDATE SKIP LOCKED") {
			t.Fatal(stmts, err)
		}
	}
}

func TestOptionalSmallIntConflictKeys(t *testing.T) {
	ctx := t.Context()
	f := query.Metric
	n, other := int16(-300), int16(1)
	create := []query.MetricSetClause{f.Id.Set(7), f.Code.Set(n), f.Slot.Set(n), f.Value.Set(0)}
	update := []query.MetricSetClause{f.Value.Set(1)}
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		c := openFeatureClient(t, dialect)
		for _, key := range []query.MetricWhereClause{f.Code.Equals(&n), f.AND(f.Slot.Equals(&n), f.Id.Equals(7))} {
			resetCapture()
			_, _, err := c.Metric.UpsertOneIf(ctx, key, create, update, f.Value.Equals(0))
			// The capture driver returns no rows for RETURNING and for the MySQL readback.
			if len(captured()) == 0 || (err != nil && !errors.Is(err, sql.ErrNoRows)) {
				t.Fatalf("%s rejected matching key %+v: %v", dialect, key, err)
			}
			if dialect == "mysql" {
				resetCapture()
				_, err := c.Metric.UpsertOne(ctx, key, create, update)
				if !errors.Is(err, sql.ErrNoRows) || len(captured()) != 3 {
					t.Fatalf("MySQL UpsertOne: %v, statements=%v", err, captured())
				}
			}
		}
		for _, invalid := range []*int16{nil, &other} {
			resetCapture()
			if _, _, err := c.Metric.UpsertOneIf(ctx, f.Code.Equals(invalid), create, update, f.Value.Equals(0)); err == nil || len(captured()) != 0 {
				t.Fatalf("%s accepted invalid key %v", dialect, invalid)
			}
		}
	}
}

func TestUpsertConflictTargets(t *testing.T) {
	ctx := context.Background()

	for _, dialect := range []string{"postgresql", "sqlite"} {
		t.Run(dialect+" partial and expression keys", func(t *testing.T) {
			c := openFeatureClient(t, dialect)
			nick := "nick"
			for _, field := range []query.AccountWhereClause{query.Account.Nickname.Equals(&nick), query.Account.Email.Equals("a@x")} {
				create := []query.AccountSetClause{query.Account.Email.Set("a@x"), query.Account.Nickname.Set(nick)}
				_, err := c.Account.UpsertOne(ctx, field, create, nil)
				if err == nil || !strings.Contains(err.Error(), "global unique key") || len(captured()) != 0 {
					t.Fatalf("unexpected conflict target: %v, statements: %v", err, captured())
				}
				if n, err := c.Account.UpsertOneExec(ctx, field, create, nil); n != 0 || err == nil || !strings.Contains(err.Error(), "global unique key") || len(captured()) != 0 {
					t.Fatalf("unexpected exec target: %v, statements: %v", err, captured())
				}
			}
		})
	}

	t.Run("compound unique target", func(t *testing.T) {
		c := openFeatureClient(t, "postgresql")
		where := query.Account.AND(query.Account.Tenant.Equals("t1"), query.Account.Email.Equals("a@x"))
		_, err := c.Account.UpsertOne(ctx, where,
			[]query.AccountSetClause{query.Account.Tenant.Set("t1"), query.Account.Email.Set("a@x")},
			[]query.AccountSetClause{query.Account.Note.Set("again")})
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("UpsertOne on empty capture rows error = %v, want sql.ErrNoRows", err)
		}
		stmts := captured()
		want := "INSERT INTO \"audit\".\"accounts\" (\"tenant\", \"email\", \"code\") VALUES ($1, $2, $3) ON CONFLICT (\"tenant\", \"email\") DO UPDATE SET \"note\" = $4 RETURNING \"id\","
		if len(stmts) != 1 || !strings.HasPrefix(stmts[0].query, want) {
			t.Fatalf("statements = %#v\nwant prefix %q", stmts, want)
		}
		assertCUID(t, stmts[0].args[2])
	})

	t.Run("do nothing loads the existing row", func(t *testing.T) {
		c := openFeatureClient(t, "postgresql")
		_, err := c.Account.UpsertOne(ctx, query.Account.Code.Equals("k1"),
			[]query.AccountSetClause{query.Account.Code.Set("k1"), query.Account.Tenant.Set("t"), query.Account.Email.Set("e")}, nil)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("error = %v, want wrapped sql.ErrNoRows when the existing row is missing", err)
		}
		stmts := captured()
		if len(stmts) != 2 || !strings.Contains(stmts[0].query, "ON CONFLICT (\"code\") DO NOTHING RETURNING") ||
			!strings.HasPrefix(stmts[1].query, "SELECT ") || !strings.HasSuffix(stmts[1].query, "WHERE \"code\" = $1 LIMIT 1") {
			t.Fatalf("statements = %#v", stmts)
		}
	})

	t.Run("mysql empty update is a no-op", func(t *testing.T) {
		c := openFeatureClient(t, "mysql")
		if _, err := c.Account.UpsertOne(ctx, query.Account.Code.Equals("k1"),
			[]query.AccountSetClause{query.Account.Code.Set("k1"), query.Account.Tenant.Set("t"), query.Account.Email.Set("e")}, nil); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("error = %v, want wrapped sql.ErrNoRows on empty capture rows", err)
		}
		stmts := captured()
		if len(stmts) != 3 || !strings.HasSuffix(stmts[0].query, " LIMIT 1 FOR UPDATE") ||
			!strings.HasPrefix(stmts[1].query, "INSERT INTO ") || strings.Contains(stmts[1].query, "DUPLICATE KEY") ||
			stmts[2].query != stmts[0].query {
			t.Fatalf("unsafe mysql upsert: %+v", stmts)
		}
	})

	t.Run("mysql non-empty update uses SELECT 1 existence lock", func(t *testing.T) {
		c := openFeatureClient(t, "mysql")
		if _, err := c.Account.UpsertOne(ctx, query.Account.Code.Equals("k1"),
			[]query.AccountSetClause{query.Account.Code.Set("k1"), query.Account.Tenant.Set("t"), query.Account.Email.Set("e")},
			[]query.AccountSetClause{query.Account.Note.Set("v2")}); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("error = %v, want wrapped sql.ErrNoRows on empty capture rows", err)
		}
		stmts := captured()
		if len(stmts) != 3 || !strings.HasPrefix(stmts[0].query, "SELECT 1 FROM ") ||
			!strings.HasSuffix(stmts[0].query, " LIMIT 1 FOR UPDATE") ||
			!strings.HasPrefix(stmts[1].query, "INSERT INTO ") ||
			!strings.HasPrefix(stmts[2].query, "SELECT ") ||
			!strings.HasSuffix(stmts[2].query, " LIMIT 1") ||
			strings.HasSuffix(stmts[2].query, " FOR UPDATE") {
			t.Fatalf("unexpected mysql update upsert statements: %+v", stmts)
		}
	})

	t.Run("mysql nested upsert uses a current read", func(t *testing.T) {
		c := openFeatureClient(t, "mysql")
		f := query.Account
		err := c.Tx(ctx, func(tx *client.Client) error {
			_, err := tx.Account.UpsertOne(ctx, f.Code.Equals("k1"),
				[]query.AccountSetClause{f.Code.Set("k1"), f.Tenant.Set("t"), f.Email.Set("e")},
				[]query.AccountSetClause{f.Note.Set("v2")})
			return err
		})
		stmts := captured()
		if !errors.Is(err, sql.ErrNoRows) || len(stmts) < 4 || !strings.HasPrefix(stmts[1].query, "SELECT 1 FROM ") ||
			!strings.HasPrefix(stmts[3].query, "SELECT ") || !strings.HasSuffix(stmts[3].query, " LIMIT 1 FOR UPDATE") {
			t.Fatalf("nested MySQL readback: err=%v statements=%+v", err, stmts)
		}
	})

	t.Run("mysql validates key before writing", func(t *testing.T) {
		c := openFeatureClient(t, "mysql")
		create := []query.AccountSetClause{query.Account.Code.Set("k1"), query.Account.Tenant.Set("t"), query.Account.Email.Set("e")}
		for _, where := range []query.AccountWhereClause{
			query.Account.Code.Equals("wrong"),
			query.Account.Code.In("k1"),
			query.Account.Tenant.Equals("t"),
			query.Account.AND(query.Account.Code.Equals("k1"), query.Account.Code.Equals("k1")),
		} {
			if _, err := c.Account.UpsertOne(ctx, where, create, nil); err == nil || len(captured()) > 0 {
				t.Fatalf("target %+v: err=%v statements=%v", where, err, captured())
			}
		}
	})

	t.Run("non-equality where is rejected", func(t *testing.T) {
		c := openFeatureClient(t, "postgresql")
		_, err := c.Account.UpsertOne(ctx, query.Account.Tenant.In("t1"),
			[]query.AccountSetClause{query.Account.Tenant.Set("t1"), query.Account.Email.Set("a@x")}, nil)
		if err == nil || !strings.Contains(err.Error(), "equality") {
			t.Fatalf("error = %v, want equality validation error", err)
		}
		if len(captured()) != 0 {
			t.Fatal("no statement should be executed")
		}
	})
}

func TestWhereRejectsUnknownFieldsAndOperators(t *testing.T) {
	ctx := context.Background()
	unknown := query.AccountWhereClause{Field: "missing", Operator: "=", Value: 1}
	badOp := query.AccountWhereClause{Field: "tenant", Operator: "LIKE", Value: "x"}
	c := openFeatureClient(t, "postgresql")

	checks := map[string]func() error{
		"DeleteMany NOT unknown": func() error { _, err := c.Account.DeleteMany(ctx, query.Account.NOT(unknown)); return err },
		"FindMany negative take": func() error { _, err := c.Account.FindMany(ctx, query.Account.Take(-1)); return err },
		"FindMany negative skip": func() error { _, err := c.Account.FindMany(ctx, query.Account.Skip(-1)); return err },
		"Query negative skip": func() error { _,err:=c.Account.Query().Skip(-1).Do(ctx);return err },
		"FindMany bad operator":  func() error { _, err := c.Account.FindMany(ctx, badOp); return err },
		"Count OR unknown": func() error {
			_, err := c.Account.Count(ctx, query.Account.OR(query.Account.Tenant.Equals("t"), unknown))
			return err
		},
		"UpdateMany unknown": func() error {
			_, err := c.Account.UpdateMany(ctx, []query.AccountWhereClause{unknown}, query.Account.Note.Set("x"))
			return err
		},
		"UpdateOne unknown":    func() error { _, err := c.Account.UpdateOne(ctx, unknown, query.Account.Note.Set("x")); return err },
		"DeleteOne unknown":    func() error { _, err := c.Account.DeleteOne(ctx, unknown); return err },
		"FindUnique unknown":   func() error { _, err := c.Account.FindUnique(ctx, unknown); return err },
		"AggregateWhere bad":   func() error { _, err := c.Account.AggregateWhere(ctx, []query.AccountWhereClause{badOp}); return err },
		"GroupByWhere empty": func() error { _, err := c.Account.GroupByWhere(ctx, nil, nil); return err },
		"GroupBy empty": func() error { _, err := c.Account.GroupBy(ctx, []string{}); return err },
		"GroupByWhere unknown": func() error { _, err := c.Account.GroupByWhere(ctx, []string{"tenant"}, []query.AccountWhereClause{unknown}); return err },
		"NOT malformed": func() error {
			_, err := c.Account.DeleteMany(ctx, query.AccountWhereClause{Field: "__NOT__", Value: "oops"})
			return err
		},
	}
	for name, run := range checks {
		resetCapture()
		if err := run(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
		if stmts := captured(); len(stmts) != 0 {
			t.Errorf("%s: no SQL should run, got %#v", name, stmts)
		}
	}

	resetCapture()
	if _, err := c.Account.DeleteMany(ctx, query.Account.OR()); err != nil {
		t.Fatal(err)
	}
	if got := captured()[0].query; got != "DELETE FROM \"audit\".\"accounts\" WHERE 1 = 0" {
		t.Fatalf("empty OR query = %q", got)
	}
}

func TestGeneratedColumnsAreNotWritable(t *testing.T) {
	ctx := context.Background()
	c := openFeatureClient(t, "postgresql")
	slug := query.AccountSetClause{Field: "slug", Value: "x"}
	if _, err := c.Account.CreateOne(ctx, query.Account.Tenant.Set("t"), slug); err == nil || !strings.Contains(err.Error(), "generated column") {
		t.Fatalf("CreateOne error = %v", err)
	}
	if _, err := c.Account.UpdateMany(ctx, nil, slug); err == nil {
		t.Fatal("UpdateMany should reject generated columns")
	}
	if _, err := c.Account.UpsertOne(ctx, query.Account.Code.Equals("k"), []query.AccountSetClause{query.Account.Code.Set("k")}, []query.AccountSetClause{slug}); err == nil {
		t.Fatal("UpsertOne should reject generated columns")
	}
	excluded := query.AccountSetClause{Value: query.ExcludedColumn("slug")}
	if _, err := c.Account.UpsertOneExec(ctx, query.Account.Code.Equals("k"), []query.AccountSetClause{query.Account.Code.Set("k")}, []query.AccountSetClause{excluded}); err == nil {
		t.Fatal("UpsertOneExec should reject EXCLUDED on generated columns")
	}
	if len(captured()) != 0 {
		t.Fatal("no SQL should run")
	}
}

func TestCreateOneGeneratesCUIDWhenOmitted(t *testing.T) {
	ctx := context.Background()
	c := openFeatureClient(t, "sqlite")
	if _, err := c.Account.Create().Set(query.Account.Tenant.Set("t"), query.Account.Email.Set("e")).Do(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("CreateOne on empty capture rows error = %v, want sql.ErrNoRows", err)
	}
	stmt := captured()[0]
	wantPrefix := "INSERT INTO \"accounts\" (\"tenant\", \"email\", \"code\") VALUES (?, ?, ?) RETURNING \"id\","
	if !strings.HasPrefix(stmt.query, wantPrefix) {
		t.Fatalf("query = %q, want prefix %q", stmt.query, wantPrefix)
	}
	assertCUID(t, stmt.args[2])

	resetCapture()
	if _, err := c.Account.CreateOne(ctx, query.Account.Code.Set("mine"), query.Account.Tenant.Set("t")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("CreateOne with explicit code error = %v, want sql.ErrNoRows", err)
	}
	if stmt := captured()[0]; len(stmt.args) != 2 || stmt.args[0] != "mine" {
		t.Fatalf("explicit code must be kept: %#v", stmt)
	}
}

func TestListValuesEncodePerDialect(t *testing.T) {
	ctx := context.Background()
	tags := []string{"a\"b", "c\\d", "e,f", "NULL"}
	for dialect, want := range map[string]string{
		"postgresql": "{\"a\\\"b\",\"c\\\\d\",\"e,f\",\"NULL\"}",
		"mysql":      "[\"a\\\"b\",\"c\\\\d\",\"e,f\",\"NULL\"]",
		"sqlite":     "[\"a\\\"b\",\"c\\\\d\",\"e,f\",\"NULL\"]",
	} {
		c := openFeatureClient(t, dialect)
		if _, err := c.Account.FindMany(ctx, query.Account.Tags.Equals(tags), query.Account.Roles.In([]model.Role{model.RoleADMIN})); err != nil {
			t.Fatal(err)
		}
		stmt := captured()[0]
		args := stmt.args
		if dialect == "mysql" && !strings.HasSuffix(stmt.query, "WHERE \x60tags\x60 = CAST(? AS JSON) AND \x60roles\x60 IN (CAST(? AS JSON))") {
			t.Errorf("mysql list predicates must compare as JSON: %q", stmt.query)
		}
		if args[0] != want {
			t.Errorf("%s: tags arg = %#v, want %#v", dialect, args[0], want)
		}
		if dialect == "postgresql" && args[1] != "{\"admin\"}" {
			t.Errorf("roles arg = %#v, want {\"admin\"}", args[1])
		}
	}
}

func TestAggregateAndGroupByWhere(t *testing.T) {
	ctx := context.Background()
	c := openFeatureClient(t, "postgresql")
	_, _ = c.Account.AggregateWhere(ctx, []query.AccountWhereClause{query.Account.Tenant.Equals("t1")},
		query.AccountAggregateOption{Fn: "min", Field: query.AccountCreatedAtColumn},
		query.AccountAggregateOption{Fn: "AVG", Field: query.AccountIdColumn})
	_, _ = c.Account.GroupByWhere(ctx, []string{query.AccountTenantColumn}, []query.AccountWhereClause{query.Account.Tenant.Equals("t1")},
		query.AccountAggregateOption{Fn: "max", Field: query.AccountCreatedAtColumn})
	stmts := captured()
	want := []string{
		"SELECT COUNT(*), MIN(\"created_at\"), AVG(\"id\") FROM \"audit\".\"accounts\" WHERE \"tenant\" = $1",
		"SELECT \"tenant\", COUNT(*), MAX(\"created_at\") FROM \"audit\".\"accounts\" WHERE \"tenant\" = $1 GROUP BY \"tenant\"",
	}
	if len(stmts) != 2 || stmts[0].query != want[0] || stmts[1].query != want[1] {
		t.Fatalf("statements = %#v\nwant %#v", stmts, want)
	}
}

func TestAggregateProjectionAndValidation(t *testing.T) {
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		c := openFeatureClient(t, dialect)
		for _, bad := range []query.AccountAggregateOption{{Fn: "AVG", Field: "unknown"}, {Fn: "UNKNOWN", Field: "id"}} {
			if _, err := c.Account.Aggregate(t.Context(), bad); err == nil {
				t.Fatalf("%s: accepted %#v", dialect, bad)
			}
			if _, err := c.Account.GroupBy(t.Context(), []string{"tenant"}, bad); err == nil {
				t.Fatalf("%s: group accepted %#v", dialect, bad)
			}
		}
		if _, err := c.Account.GroupBy(t.Context(), []string{"tenant", "unknown"}); err == nil || len(captured()) != 0 {
			t.Fatalf("%s: invalid projection reached database: %#v, %v", dialect, captured(), err)
		}
		// Force the builder to grow after quoting several mapped fields.
		fields := []string{"tenant", "created_at", "email"}
		_, _ = c.Account.GroupBy(t.Context(), fields,
			query.AccountAggregateOption{Fn: "min", Field: "created_at"},
			query.AccountAggregateOption{Fn: "MAX", Field: "id"})
		got := captured()
		projection := "\"tenant\", \"created_at\", \"email\""
		if dialect == "mysql" {
			projection = strings.ReplaceAll(projection, "\"", "\x60")
		}
		if len(got) != 1 || !strings.HasPrefix(got[0].query, "SELECT "+projection+", COUNT(*), MIN(") ||
			!strings.HasSuffix(got[0].query, " GROUP BY "+projection) {
			t.Fatalf("%s: unexpected projection: %#v", dialect, got)
		}
	}
}

type retryConn struct {
	featureConn
	fail error
	inserts, reads int
}

type retryConnector struct{ *retryConn }
func (c retryConnector) Connect(context.Context) (driver.Conn, error) { return c.retryConn, nil }
func (retryConnector) Driver() driver.Driver { return featureDriver{} }
func (c *retryConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	c.reads++
	return &emptyRows{}, nil
}
func (c *retryConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(q, "INSERT") {
		c.inserts++
		if c.inserts == 1 {
			return nil, c.fail
		}
	}
	return driver.RowsAffected(1), nil
}

func TestMySQLInsertRetry(t *testing.T) {
	for _, tc := range []struct{code uint16; nested bool; reads, inserts int}{
		{1213, false, 2, 2}, {1062, false, 2, 1}, {1213, true, 1, 1}, {1146, false, 1, 1},
	} {
		failure := fmt.Errorf("insert: %w", &mysql.MySQLError{Number:tc.code})
		conn := &retryConn{fail: errors.Join(errors.New("write"), failure)}
		db := sql.OpenDB(retryConnector{conn})
		c := client.New(db, client.WithDialect("mysql"))
		write := func(c *client.Client) error {
			f := query.Account
			_, err := c.Account.UpsertOneExec(t.Context(), f.Code.Equals("a"), []query.AccountSetClause{f.Code.Set("a"), f.Email.Set("a@b")}, nil)
			return err
		}
		var err error
		if tc.nested {
			err = c.Tx(t.Context(), write)
		} else {
			err = write(c)
		}
		db.Close()
		if conn.inserts != tc.inserts || conn.reads != tc.reads || (tc.inserts == 2 && err != nil) || (tc.inserts == 1 && !errors.Is(err, failure)) {
			t.Fatalf("%+v: reads=%d inserts=%d err=%v", tc, conn.reads, conn.inserts, err)
		}
	}
}

func TestReadOnlySavepoint(t *testing.T) {
 c:=openFeatureClient(t,"postgresql")
 ctx:=t.Context()
 err:=c.TxWithOptions(ctx,&sql.TxOptions{ReadOnly:true},func(tx *client.Client) error{
  if err:=tx.TxWithOptions(ctx,&sql.TxOptions{ReadOnly:false},func(*client.Client)error{t.Fatal("writable savepoint");return nil});err==nil {t.Fatal("expected read-only conflict")}
  return tx.Tx(ctx,func(*client.Client)error{return nil})
 })
 if err!=nil || len(captured())!=2 {t.Fatal(err,captured())}
}

func TestNestedTxOptions(t *testing.T) {
	ctx := t.Context()
	c := openFeatureClient(t, "postgresql")
	opts := &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	err := c.TxWithOptions(ctx, opts, func(tx *client.Client) error {
		for _, bad := range []*sql.TxOptions{{ReadOnly: true}, {Isolation: sql.LevelSerializable}} {
			if err := tx.TxWithOptions(ctx, bad, func(*client.Client) error {
				t.Fatal("unexpected callback")
				return nil
			}); err == nil || len(captured()) != 0 {
				t.Fatalf("nested opts %+v: %v, SQL=%v", bad, err, captured())
			}
		}
		return tx.TxWithOptions(ctx, opts, func(*client.Client) error { return nil })
	})
	if err != nil || len(captured()) != 2 {
		t.Fatal(err, captured())
	}
}

func TestSavepointRollbackFailure(t *testing.T) {
	db, err := sql.Open("capture_features", "rollback")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	calls := 0
	c := client.New(db, client.WithErrorHandler(func(err error) error {
		calls++
		return err
	}))
	cause := errors.New("nested failure")
	err = c.Tx(ctx, func(tx *client.Client) error {
		return tx.Tx(ctx, func(*client.Client) error { return cause })
	})
	if !errors.Is(err, cause) || !errors.Is(err, errCaptureFail) || calls != 1 {
		t.Fatalf("rollback error = %v, handler calls = %d", err, calls)
	}
	defer func() {
		if p := recover(); p != cause || calls != 1 {
			t.Fatalf("panic = %v, handler calls = %d", p, calls)
		}
	}()
	_ = c.Tx(ctx, func(tx *client.Client) error {
		return tx.Tx(ctx, func(*client.Client) error { panic(cause) })
	})
}

func TestNestedTxUsesSavepoints(t *testing.T) {
	ctx := context.Background()
	c := openFeatureClient(t, "postgresql")
	errInner := errors.New("inner failed")
	err := c.Tx(ctx, func(tx *client.Client) error {
		if err := tx.Tx(ctx, func(inner *client.Client) error { return errInner }); !errors.Is(err, errInner) {
			return fmt.Errorf("nested Tx error = %v", err)
		}
		return tx.Tx(ctx, func(inner *client.Client) error {
			return inner.Tx(ctx, func(*client.Client) error { return nil })
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, stmt := range captured() {
		got = append(got, stmt.query)
	}
	want := []string{
		"SAVEPOINT gco_sp_1", "ROLLBACK TO SAVEPOINT gco_sp_1", "RELEASE SAVEPOINT gco_sp_1",
		"SAVEPOINT gco_sp_2", "SAVEPOINT gco_sp_3", "RELEASE SAVEPOINT gco_sp_3", "RELEASE SAVEPOINT gco_sp_2",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("savepoint statements = %#v, want %#v", got, want)
	}
}

type classifiedError struct{ cause error }

func (e *classifiedError) Error() string { return "classified: " + e.cause.Error() }
func (e *classifiedError) Unwrap() error { return e.cause }

func TestErrorHandlerWrapsDatabaseErrors(t *testing.T) {
	ctx := context.Background()
	calls := 0
	c := openFeatureClient(t, "sqlite", client.WithErrorHandler(func(err error) error {
		calls++
		return &classifiedError{cause: err}
	}))
	_, err := c.Account.CreateOne(ctx, query.Account.Tenant.Set("FAIL"), query.Account.Email.Set("e"))
	var classified *classifiedError
	if !errors.As(err, &classified) || !errors.Is(err, errCaptureFail) || !strings.HasPrefix(err.Error(), "Account.CreateOne: ") {
		t.Fatalf("CreateOne error = %v", err)
	}
	if _, err := c.RawExec(ctx, "FAIL"); !errors.As(err, &classified) {
		t.Fatalf("RawExec error = %v", err)
	}
	if _, err := c.Account.FindMany(ctx, query.AccountWhereClause{Field: "missing", Operator: "="}); errors.As(err, &classified) {
		t.Fatal("validation errors are not database errors and must not reach the handler")
	}
	if calls != 2 {
		t.Fatalf("handler calls = %d, want 2", calls)
	}

	// Single-record query misses route sql.ErrNoRows through WithErrorHandler.
	for name, run := range map[string]func() error{
		"FindUnique":  func() error { _, err := c.Account.FindUnique(ctx, query.Account.Code.Equals("missing")); return err },
		"FindFirst":   func() error { _, err := c.Account.FindFirst(ctx, query.Account.Code.Equals("missing")); return err },
		"Query.First": func() error { _, err := c.Account.Query().Where(query.Account.Code.Equals("missing")).First(ctx); return err },
	} {
		err := run()
		var cErr *classifiedError
		if !errors.As(err, &cErr) || !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s miss error = %v, want classified sql.ErrNoRows", name, err)
		}
	}
	if calls != 5 {
		t.Fatalf("handler calls after not-found queries = %d, want 5", calls)
	}

	typedNil := openFeatureClient(t, "sqlite", client.WithErrorHandler(func(err error) error {
		var none *classifiedError
		return none
	}))
	if _, err := typedNil.RawExec(ctx, "FAIL"); err == nil || !errors.Is(err, errCaptureFail) {
		t.Fatalf("typed-nil handler result should keep the original error, got %v", err)
	}
}
`

const listCodecInternalTestSource = `package client

import (
	"errors"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"example.com/gentest/gen/query"
)

func roundTripList[T any](t *testing.T, dialect string, in []T) []T {
	t.Helper()
	v, err := listValue{dialect: dialect, list: in}.Value()
	if err != nil {
		t.Fatalf("%s Value(%#v): %v", dialect, in, err)
	}
	var out []T
	if err := (listScanner{dialect: dialect, dest: &out}).Scan(v); err != nil {
		t.Fatalf("%s Scan(%#v): %v", dialect, v, err)
	}
	return out
}

func TestTimeConflictKeyComparison(t *testing.T) {
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("east", 3600))
	// Different location pointers can still be structurally equal.
	copyZone := stamp.In(time.FixedZone("east", 3600))
	if stamp == copyZone || !reflect.DeepEqual(stamp, copyZone) {
		t.Fatal("invalid location fixture")
	}
	for _, other := range []any{stamp, &stamp, copyZone, &copyZone} {
		if !sameKeyValue(stamp, other) || !sameKeyValue(other, stamp) {
			t.Fatalf("rejected matching time key %v", other)
		}
	}
	// Equal instants alone never implied equal conflict keys.
	for _, other := range []any{stamp.UTC(), stamp.Add(time.Nanosecond), (*time.Time)(nil), nil, []byte("east")} {
		if sameKeyValue(stamp, other) || sameKeyValue(other, stamp) {
			t.Fatalf("accepted mismatched time key %v", other)
		}
	}
}

func TestGroupProjectionBuffer(t *testing.T) {
	quote := func(_ *Client, field string) (string, error) { return field, nil }
	var empty strings.Builder
	if _, err := appendGroupFields(&empty, nil, nil, quote); err == nil || empty.Cap() != 0 {
		t.Fatal("empty group fields must fail before allocating SQL")
	}
	fields := []string{"email", "score"}
	allocs := testing.AllocsPerRun(100, func() {
		var b strings.Builder
		projection, err := appendGroupFields(&b, nil, fields, quote)
		if err != nil || projection != "email, score" || b.String() != "SELECT email, score, COUNT(*)" {
			t.Fatal(projection, b.String(), err)
		}
	})
	if allocs > 1 {
		t.Fatalf("short group projection allocated %.0f times, want one buffer", allocs)
	}
}

func TestPGArrayQuotedCommasDoNotInflateCapacity(t *testing.T) {
	// Test both the specialized string decoder and the named-type fallback.
	type label string
	text := strings.Repeat(",", 1<<20)
	plain := roundTripList(t, "postgresql", []string{text})
	named := roundTripList(t, "postgresql", []label{label(text)})
	if len(plain) != 1 || plain[0] != text || len(named) != 1 || string(named[0]) != text {
		t.Fatal("quoted element did not round trip")
	}
	if cap(plain) > 512 || cap(named) > 512 {
		t.Fatalf("one element reserved %d / %d slots", cap(plain), cap(named))
	}
}

func TestIntArrayBuffer(t *testing.T) {
	values := [...]int64{0, 9, -10, 99, 100, -1000, 10000, 99_999_999, 100_000_000, 1<<63 - 1, -1 << 63}
	ids := make([]int64, 1000)
	for i := range ids {
		ids[i] = values[i%len(values)]
	}
	checkIntArrayBuffer(t, ids)

	for _, pair := range [][2]int64{
		{1_000_000, 9_999_999},
		{9_999_999, 10_000_000},
		{1_000_000, 999_999},
		{1<<63 - 1, -1 << 63},
	} {
		for i := range ids[:128] {
			ids[i] = pair[0]
		}
		for i := 128; i < len(ids); i++ {
			ids[i] = pair[1]
		}
		checkIntArrayBuffer(t, ids)
	}
}

func checkIntArrayBuffer(t *testing.T, ids []int64) {
	t.Helper()
	want, err := json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	allocs := testing.AllocsPerRun(10, func() { got = formatIntArray(ids, nil, '[', ']') })
	if got != string(want) {
		t.Fatalf("integer array %d to %d differs from json.Marshal", ids[0], ids[len(ids)-1])
	}
	if allocs > 1 {
		t.Fatalf("integer array %d to %d used %.0f allocations, want one buffer", ids[0], ids[len(ids)-1], allocs)
	}
}

func TestListCodecRoundTrips(t *testing.T) {
	ts := time.Date(2024, 1, 2, 3, 4, 5, 123456000, time.UTC)
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		if got := roundTripList(t, dialect, []string{"plain", "tags", "go-orm"}); !reflect.DeepEqual(got, []string{"plain", "tags", "go-orm"}) {
			t.Errorf("%s plain strings = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []string{"中文", "go-🚀", "plain"}); !reflect.DeepEqual(got, []string{"中文", "go-🚀", "plain"}) {
			t.Errorf("%s utf8 strings = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []string{"a\"b", "c\\d", "e,f", "{g}", "NULL", "", " h ", "a<b&c>d"}); !reflect.DeepEqual(got, []string{"a\"b", "c\\d", "e,f", "{g}", "NULL", "", " h ", "a<b&c>d"}) {
			t.Errorf("%s strings = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []int{0, -1, 42}); !reflect.DeepEqual(got, []int{0, -1, 42}) {
			t.Errorf("%s int = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []int32{-7, 7}); !reflect.DeepEqual(got, []int32{-7, 7}) {
			t.Errorf("%s int32 = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []int16{-3, 3}); !reflect.DeepEqual(got, []int16{-3, 3}) {
			t.Errorf("%s int16 = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []int64{1, -2, 1 << 40}); !reflect.DeepEqual(got, []int64{1, -2, 1 << 40}) {
			t.Errorf("%s ints = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []float64{1.5, -2e21}); !reflect.DeepEqual(got, []float64{1.5, -2e21}) {
			t.Errorf("%s floats = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []bool{true, false}); !reflect.DeepEqual(got, []bool{true, false}) {
			t.Errorf("%s bools = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []time.Time{ts}); len(got) != 1 || !got[0].Equal(ts) {
			t.Errorf("%s times = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, [][]byte{{0, 1, 0xff}}); !reflect.DeepEqual(got, [][]byte{{0, 1, 0xff}}) {
			t.Errorf("%s bytes = %#v", dialect, got)
		}
		if got := roundTripList(t, dialect, []json.RawMessage{json.RawMessage("{\"k\":[1,2]}")}); len(got) != 1 || string(got[0]) != "{\"k\":[1,2]}" {
			t.Errorf("%s json = %#v", dialect, got)
		}
		if got := roundTripList[string](t, dialect, nil); got == nil || len(got) != 0 {
			t.Errorf("%s nil list should encode as an empty list, got %#v", dialect, got)
		}
	}
}

func TestListScannerParsesPostgresOutput(t *testing.T) {
	var tags []string
	if err := (listScanner{dialect: "postgresql", dest: &tags}).Scan([]byte("{plain,\"quoted, x\",NULL,\"back\\\\slash\"}")); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tags, []string{"plain", "quoted, x", "", "back\\slash"}) {
		t.Fatalf("tags = %#v", tags)
	}
	var times []time.Time
	if err := (listScanner{dialect: "postgresql", dest: &times}).Scan("{\"2024-01-02 03:04:05.5\",\"2024-01-02 03:04:05+02\"}"); err != nil {
		t.Fatal(err)
	}
	if times[0].Nanosecond() != 500000000 || times[1].UTC().Hour() != 1 {
		t.Fatalf("times = %#v", times)
	}
	var bounded []int
	if err := (listScanner{dialect: "postgresql", dest: &bounded}).Scan("[0:1]={7,8}"); err != nil || !reflect.DeepEqual(bounded, []int{7, 8}) {
		t.Fatalf("bounded = %#v, %v", bounded, err)
	}
	if err := (listScanner{dialect: "postgresql", dest: &bounded}).Scan(nil); err != nil || bounded != nil {
		t.Fatalf("NULL list = %#v, %v", bounded, err)
	}
	for _, bad := range []string{"{{1,2},{3,4}}", "{\"open", "1,2", "{1,x}"} {
		var ints []int
		if err := (listScanner{dialect: "postgresql", dest: &ints}).Scan(bad); err == nil {
			t.Errorf("Scan(%q) should fail, got %#v", bad, ints)
		}
	}
	var notSlice string
	if err := (listScanner{dialect: "postgresql", dest: &notSlice}).Scan("{}"); err == nil || !strings.Contains(err.Error(), "pointer to a slice") {
		t.Fatalf("non-slice destination error = %v", err)
	}
}

func TestJSONListValidation(t *testing.T) {
	for _, dialect := range []string{"mysql", "sqlite"} {
		for _, input := range []string{
			"[01]", "[-01]", "[+7]", "[NaN]", "[+Inf]", "[-Inf]", "[0x1p2]",
			"[1_2]", "[.5]", "[1.]", "[1,]", "[\v1]", "[1,\x002]", "[1\f]", "\u00a0[1]",
		} {
			for _, dest := range []any{new([]float64), new([]int), new([]int16), new([]int64)} {
				if err := (listScanner{dialect, dest}).Scan(input); err == nil {
					t.Errorf("%s accepted invalid JSON %q as %T", dialect, input, dest)
				}
			}
		}
		for _, input := range []string{"\v[true]", "[true,\ffalse]", "[null\x00]", "[\"a\"\v]"} {
			for _, dest := range []any{new([]bool), new([]string)} {
				if err := (listScanner{dialect, dest}).Scan([]byte(input)); err == nil {
					t.Errorf("%s accepted invalid JSON %q as %T", dialect, input, dest)
				}
			}
		}
		var floats []float64
		if err := (listScanner{dialect, &floats}).Scan(" [\n-0, null, 1.25e+2, -1E-1]\r"); err != nil || !reflect.DeepEqual(floats, []float64{0, 0, 125, -0.1}) {
			t.Errorf("%s valid floats: %v, %v", dialect, floats, err)
		}
		var ints []int16
		if err := (listScanner{dialect, &ints}).Scan("[-32768,\t0, -0, 32767]"); err != nil || !reflect.DeepEqual(ints, []int16{-32768, 0, 0, 32767}) {
			t.Errorf("%s valid integers: %v, %v", dialect, ints, err)
		}
	}
}

func TestJSONListUTF8(t *testing.T) {
	var tags []string
	if ok, err := scanListFast("mysql", &tags, "[\"中文\",\"🚀\",\"�\"]"); err != nil || !ok || !reflect.DeepEqual(tags, []string{"中文", "🚀", "�"}) {
		t.Fatalf("UTF-8 fast path: %q, %v, %v", tags, ok, err)
	}
	for _, input := range []string{"[\"\xff\"]", "[\"中文\xe2\x82\"]", "[\"\\u4e2d文\"]", "[\"\\ud800\"]"} {
		var want []string
		if err := json.Unmarshal([]byte(input), &want); err != nil {
			t.Fatal(err)
		}
		if err := (listScanner{"sqlite", &tags}).Scan(input); err != nil || !reflect.DeepEqual(tags, want) {
			t.Fatalf("%q: got %q, %v, want %q", input, tags, err, want)
		}
	}
}

func TestJSONNumberGrammar(t *testing.T) {
	for _, sign := range []string{"", "+", "-"} {
		for _, whole := range []string{"", "0", "00", "01", "1", "10", "0x2", "1_2", "NaN", "Infinity"} {
			for _, fraction := range []string{"", ".", ".1", ".00", ".1.1"} {
				for _, exp := range []string{"", "E", "E+", "e2", "E-02", "e+3", "e1_0", "e999"} {
					input := "[" + sign + whole + fraction + exp + "]"
					var want, got []float64
					ref := json.Unmarshal([]byte(input), &want)
					err := (listScanner{"sqlite", &got}).Scan(input)
					if (ref == nil) != (err == nil) || (err == nil && !reflect.DeepEqual(want, got)) {
						t.Fatalf("%s: json=%v (%v), scan=%v (%v)", input, want, ref, got, err)
					}
				}
			}
		}
	}
}

func TestShortTagDoesNotRetainLargeJSON(t *testing.T) {
	body := "[\"tag\",\"" + strings.Repeat("x", 512<<10) + "\"]"
	for _, dialect := range []string{"mysql", "sqlite"} {
		var tags []string
		if err := (listScanner{dialect, &tags}).Scan(body); err != nil || len(tags) != 2 || tags[0] != "tag" || len(tags[1]) != 512<<10 {
			t.Fatalf("%s list scan: %v", dialect, err)
		}
		// Check ownership directly, without depending on heap or GC timing.
		if unsafe.StringData(tags[0]) == unsafe.StringData(body[2:]) {
			t.Errorf("%s short tag pins entire input", dialect)
		}
	}
}

type inlineText struct {
	buf [16]byte
	view []byte
}

func (v *inlineText) Scan(src any) error {
	n := copy(v.buf[:], src.([]byte))
	v.view = v.buf[:n]
	return nil
}

func TestRawScannerStorage(t *testing.T) {
	db := sql.OpenDB(&stubRowsConnector{onQuery: func(string, []driver.NamedValue) (driver.Rows, error) {
		return &stubRows{cols: []string{"Text"}, rows: [][]driver.Value{{[]byte("alpha")}, {[]byte("bravo")}}}, nil
	}})
	defer db.Close()
	type row struct{ Text inlineText }
	rows, err := Raw[row](t.Context(), New(db), "SELECT Text")
	if err != nil || len(rows) != 2 || string(rows[0].Text.view) != "alpha" || string(rows[1].Text.view) != "bravo" {
		t.Fatalf("scanner values across rows: %+v, %v", rows, err)
	}
}

func TestRawOptionalStringTime(t *testing.T) {
	stamp := time.Date(2026, 2, 3, 4, 5, 6, 123456789, time.FixedZone("offset", 19800))
	db := sql.OpenDB(&stubRowsConnector{onQuery: func(string, []driver.NamedValue) (driver.Rows, error) {
		return &stubRows{cols: []string{"Stamp"}, rows: [][]driver.Value{{stamp}, {nil}, {stamp.UTC()}}}, nil
	}})
	defer db.Close()
	type row struct{ Stamp *string }
	rows, err := Raw[row](t.Context(), New(db), "SELECT Stamp")
	if err != nil || len(rows) != 3 || rows[0].Stamp == nil || *rows[0].Stamp != stamp.Format(time.RFC3339Nano) ||
		rows[1].Stamp != nil || rows[2].Stamp == nil || *rows[2].Stamp != stamp.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("time to optional string: %+v, %v", rows, err)
	}
}

func TestJSONListFastScannerAndWallTimeEdgeCases(t *testing.T) {
	var strs []string
	if err := (listScanner{dialect: "mysql", dest: &strs}).Scan([]byte(" [ \"a\" , null , \"b\" ] ")); err != nil || !reflect.DeepEqual(strs, []string{"a", "", "b"}) {
		t.Fatalf("mysql json strings with null = %#v, %v", strs, err)
	}
	if err := (listScanner{dialect: "mysql", dest: &strs}).Scan([]byte("[]")); err != nil || strs == nil || len(strs) != 0 {
		t.Fatalf("mysql json empty = %#v, %v", strs, err)
	}
	var ints []int64
	if err := (listScanner{dialect: "mysql", dest: &ints}).Scan([]byte("[1, null, -42]")); err != nil || !reflect.DeepEqual(ints, []int64{1, 0, -42}) {
		t.Fatalf("mysql json ints with null = %#v, %v", ints, err)
	}
	var bools []bool
	if err := (listScanner{dialect: "mysql", dest: &bools}).Scan([]byte("[true, null, false]")); err != nil || !reflect.DeepEqual(bools, []bool{true, false, false}) {
		t.Fatalf("mysql json bools with null = %#v, %v", bools, err)
	}
	for _, bad := range []string{"[\"open", "[1, \"bad\"]", "not-json"} {
		var out []int
		if err := (listScanner{dialect: "mysql", dest: &out}).Scan([]byte(bad)); err == nil {
			t.Errorf("mysql invalid json %q should fail, got %#v", bad, out)
		}
	}

	got, err := parseScannedTime([]byte("2026-12-27 10:00:00.123"))
	want := time.Date(2026, 12, 27, 10, 0, 0, 123000000, time.UTC)
	if err != nil || !got.Equal(want) {
		t.Fatalf("parseScannedTime mysql text = %v, %v", got, err)
	}
	gotTZ, err := parseScannedTime("2026-12-27T12:00:00+02:00")
	if err != nil || gotTZ.UTC().Hour() != 10 {
		t.Fatalf("parseScannedTime tz = %v, %v", gotTZ, err)
	}
	for _, bad := range []string{"2026-02-30 10:00:00", "2026-12-27 10:00:00.", "2026-13-01 00:00:00"} {
		if ts, err := parseScannedTime([]byte(bad)); err == nil {
			t.Errorf("parseScannedTime(%q) should fail, got %v", bad, ts)
		}
	}
}

func TestPostgresFastPathRegressions(t *testing.T) {
	// 1. Pooled CUID generator: concurrent uniqueness across multiple buffer refills.
	const workers, perWorker = 8, 128
	ch := make(chan string, workers*perWorker)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWorker {
				ch <- newCUID()
			}
		}()
	}
	wg.Wait()
	close(ch)
	seen := make(map[string]struct{}, workers*perWorker)
	for id := range ch {
		if len(id) != 25 || id[0] != 'c' {
			t.Fatalf("unexpected CUID format: %q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate CUID generated: %q", id)
		}
		seen[id] = struct{}{}
	}

	// 2. FindUnique PK fast path across PostgreSQL, SQLite, and MySQL.
	for _, tc := range []struct {
		dialect string
		want    string
	}{
		{"postgresql", "FROM \"audit\".\"accounts\" WHERE \"id\" = $1 LIMIT 1"},
		{"sqlite", "FROM \"accounts\" WHERE \"id\" = ? LIMIT 1"},
		{"mysql", "FROM " + string(rune(96)) + "accounts" + string(rune(96)) + " WHERE " + string(rune(96)) + "id" + string(rune(96)) + " = ? LIMIT 1"},
	} {
		var gotQuery string
		var gotArgs []driver.Value
		db := sql.OpenDB(&stubRowsConnector{
			onQuery: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				gotQuery = q
				gotArgs = make([]driver.Value, len(args))
				for i, a := range args {
					gotArgs[i] = a.Value
				}
				return &stubRows{}, nil
			},
		})
		defer db.Close()
		c := New(db, WithDialect(tc.dialect))
		_, _ = c.Account.FindUnique(context.Background(), query.Account.Id.Equals(42))
		if !strings.Contains(gotQuery, tc.want) {
			t.Fatalf("%s FindUnique PK query = %q, want substring %q", tc.dialect, gotQuery, tc.want)
		}
		if len(gotArgs) != 1 || gotArgs[0] != int64(42) {
			t.Fatalf("%s FindUnique PK args = %#v, want [int64(42)]", tc.dialect, gotArgs)
		}
	}

	// 3. optStringScanner: NULL, string, owned []byte copy, and non-string fallback.
	var sp *string
	raw := []byte("owned")
	if err := (optStringScanner{&sp}).Scan(raw); err != nil || sp == nil || *sp != "owned" {
		t.Fatalf("optStringScanner([]byte) = %v, %v", sp, err)
	}
	raw[0] = 'X'
	if *sp != "owned" {
		t.Fatalf("optStringScanner aliased source []byte: got %q", *sp)
	}
	if err := (optStringScanner{&sp}).Scan(nil); err != nil || sp != nil {
		t.Fatalf("optStringScanner(nil) = %v, %v", sp, err)
	}
	if err := (optStringScanner{&sp}).Scan(int64(99)); err != nil || sp == nil || *sp != "99" {
		t.Fatalf("optStringScanner(int64) = %v, %v", sp, err)
	}

	// 4. appendValuesPlaceholders fast path (1..16) and fallback (>16).
	for _, n := range []int{1, 9, 10, 16, 17} {
		for _, dialect := range []string{"postgresql", "mysql"} {
			c := &Client{dialect: dialect}
			var b strings.Builder
			c.appendValuesPlaceholders(&b, n)
			var want strings.Builder
			want.WriteString(") VALUES (")
			for i := 1; i <= n; i++ {
				if i > 1 {
					want.WriteString(", ")
				}
				if dialect == "postgresql" {
					want.WriteString(fmt.Sprintf("$%d", i))
				} else {
					want.WriteByte('?')
				}
			}
			want.WriteByte(')')
			if b.String() != want.String() {
				t.Fatalf("%s appendValuesPlaceholders(%d) = %q, want %q", dialect, n, b.String(), want.String())
			}
		}
	}

	// 5. driverArg native value coercion.
	sVal, iVal, i64Val, bVal := "hi", 7, int64(9), true
	var nilStr *string
	var nilInt *int
	if driverArg(int(5)) != int64(5) || driverArg(int16(3)) != int64(3) || driverArg(int32(4)) != int64(4) {
		t.Fatal("driverArg did not coerce integer scalars to int64")
	}
	if driverArg(&sVal) != "hi" || driverArg(nilStr) != nil || driverArg(&iVal) != int64(7) || driverArg(nilInt) != nil || driverArg(&i64Val) != int64(9) || driverArg(&bVal) != true {
		t.Fatal("driverArg pointer handling mismatch")
	}

	// 6. Hoisted Raw[T] scanRowsToStructs: multi-row non-NULL -> NULL -> non-NULL without aliasing.
	db := sql.OpenDB(&stubRowsConnector{
		onQuery: func(string, []driver.NamedValue) (driver.Rows, error) {
			return &stubRows{
				cols: []string{"id", "note", "tags"},
				rows: [][]driver.Value{
					{"r1", "alice", "{\"a\",\"b\"}"},
					{"r2", nil, nil},
					{"r3", "bob", "{\"c\"}"},
				},
			}, nil
		},
	})
	defer db.Close()
	c := New(db, WithDialect("postgresql"))
	type rawRow struct {
		ID   string   ` + "`db:\"id\"`" + `
		Note *string  ` + "`db:\"note\"`" + `
		Tags []string ` + "`db:\"tags\"`" + `
	}
	gotRows, err := Raw[rawRow](context.Background(), c, "SELECT id, note, tags FROM t")
	if err != nil || len(gotRows) != 3 {
		t.Fatalf("Raw[rawRow] = %#v, %v", gotRows, err)
	}
	if gotRows[0].Note == nil || *gotRows[0].Note != "alice" || !reflect.DeepEqual(gotRows[0].Tags, []string{"a", "b"}) {
		t.Fatalf("row 0 = %#v", gotRows[0])
	}
	if gotRows[1].Note != nil || gotRows[1].Tags != nil {
		t.Fatalf("row 1 should have nil Note and Tags, got %#v", gotRows[1])
	}
	if gotRows[2].Note == nil || *gotRows[2].Note != "bob" || !reflect.DeepEqual(gotRows[2].Tags, []string{"c"}) {
		t.Fatalf("row 2 = %#v", gotRows[2])
	}
	if gotRows[0].Note == gotRows[2].Note {
		t.Fatal("row 0 and row 2 aliased the same *string pointer")
	}
}

// A driver may recycle its storage after Next and invalidate it on Close.
type recyclingBlobRows struct {
	buf [2]byte
	n byte
}

func (*recyclingBlobRows) Columns() []string { return []string{"body"} }
func (*recyclingBlobRows) ColumnTypeDatabaseTypeName(int) string { return "BLOB" }
func (r *recyclingBlobRows) Close() error {
	clear(r.buf[:])
	return nil
}
func (r *recyclingBlobRows) Next(dest []driver.Value) error {
	if r.n == 2 {
		return io.EOF
	}
	r.n++
	r.buf = [2]byte{r.n, 0xff}
	dest[0] = r.buf[:]
	return nil
}

func TestMapRowsOwnDriverBytes(t *testing.T) {
	db := sql.OpenDB(&stubRowsConnector{onQuery: func(string, []driver.NamedValue) (driver.Rows, error) {
		return &recyclingBlobRows{}, nil
	}})
	defer db.Close()
	c := New(db, WithDialect("sqlite"))
	check := func(rows []map[string]any, err error) {
		t.Helper()
		if err != nil || len(rows) != 2 || !reflect.DeepEqual(rows[0]["body"], []byte{1, 0xff}) || !reflect.DeepEqual(rows[1]["body"], []byte{2, 0xff}) {
			t.Fatalf("map rows after Close: %#v, err=%v", rows, err)
		}
		rows[1]["body"].([]byte)[0] = 9
		if rows[0]["body"].([]byte)[0] != 1 {
			t.Fatal("rows share binary storage")
		}
	}
	check(c.RawRows(t.Context(), "SELECT body FROM files"))
	check(c.Event.BulkCreate(make([]query.EventCreateInput, 2)).DoReturningValues(t.Context()))
}

type closeFailRows struct{
 stubRows
 err error
 closed int
}
func(r *closeFailRows) Close()error{r.closed++;return r.err}
func(*closeFailRows) HasNextResultSet()bool{return true}
func(*closeFailRows) NextResultSet()error{return io.EOF}

func TestReadCleanupOnPanic(t *testing.T) {
	rows := &closeFailRows{
		stubRows: stubRows{cols: []string{"Value"}, rows: [][]driver.Value{{int64(1)}}},
		err: errors.New("close failed"),
	}
	db := sql.OpenDB(&stubRowsConnector{onQuery: func(string, []driver.NamedValue) (driver.Rows, error) {
		return rows, nil
	}})
	defer db.Close()
	defer func() {
		if got := recover(); got != "handler panic" {
			t.Fatalf("lost handler panic: %v", got)
		}
		if rows.closed != 1 || db.Stats().InUse != 0 {
			t.Fatalf("closed %d times, connections in use %d", rows.closed, db.Stats().InUse)
		}
	}()
	// The driver returns one column for a multi-column model. Handle the
	// resulting scan error while rows are still open.
	c := New(db, WithErrorHandler(func(error) error { panic("handler panic") }))
	_, _ = c.Account.FindMany(t.Context())
}

func TestReadCloseErrors(t *testing.T) {
	for _, op := range []string{"FindMany", "GroupBy", "Raw", "RawRows", "RawInvalid"} {
		t.Run(op, func(t *testing.T) {
			rows := &closeFailRows{err: errors.New("close failed")}
			db := sql.OpenDB(&stubRowsConnector{onQuery: func(string, []driver.NamedValue) (driver.Rows, error) {
				return rows, nil
			}})
			defer db.Close()
			c := New(db)
			var err error
			switch op {
			case "FindMany":
				_, err = c.Account.FindMany(t.Context())
			case "GroupBy":
				_, err = c.Account.GroupBy(t.Context(), []string{"id"})
			case "Raw":
				_, err = Raw[struct{}](t.Context(), c, "SELECT 1")
			case "RawRows":
				_, err = c.RawRows(t.Context(), "SELECT 1")
			case "RawInvalid":
				_, err = Raw[int](t.Context(), c, "SELECT 1")
			}
			if rows.closed != 1 {
				t.Fatalf("closed %d times", rows.closed)
			}
			if op == "RawInvalid" {
				if err == nil || !strings.Contains(err.Error(), "must be a struct") {
					t.Fatalf("scan error lost: %v", err)
				}
			} else if !errors.Is(err, rows.err) {
				t.Fatalf("close error lost: %v", err)
			}
		})
	}
}

type stubRowsConnector struct {
	onQuery func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c *stubRowsConnector) Connect(context.Context) (driver.Conn, error) { return stubConn{c.onQuery}, nil }
func (c *stubRowsConnector) Driver() driver.Driver                        { return nil }

type stubConn struct {
	onQuery func(string, []driver.NamedValue) (driver.Rows, error)
}

func (stubConn) Prepare(string) (driver.Stmt, error) { return nil, io.EOF }
func (stubConn) Close() error                        { return nil }
func (stubConn) Begin() (driver.Tx, error)           { return nil, io.EOF }
func (c stubConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.onQuery(q, args)
}

type stubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil

}

func TestNewCUIDIsUnique(t *testing.T) {
	seen := make(map[string]bool, 10000)
	for i := 0; i < 10000; i++ {
		id := newCUID()
		if len(id) != 25 || id[0] != 'c' || seen[id] {
			t.Fatalf("bad or duplicate cuid %q", id)
		}
		seen[id] = true
	}
}

func TestBulkRowsPerStatement(t *testing.T) {
	pg := &Client{dialect: "postgresql"}
	sqlite := &Client{dialect: "sqlite"}
	if got := pg.bulkRowsPerStatement(0, 13); got != 65535/13 {
		t.Errorf("pg default = %d", got)
	}
	if got := pg.bulkRowsPerStatement(10, 13); got != 10 {
		t.Errorf("pg explicit = %d", got)
	}
	if got := sqlite.bulkRowsPerStatement(1 << 30, 2); got != 32766/2 {
		t.Errorf("sqlite clamp = %d", got)
	}
	if got := sqlite.bulkRowsPerStatement(0, 40000); got != 0 {
		t.Errorf("wide rows = %d", got)
	}
}
`

const sqliteRuntimeTestSource = `package client_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

const sqliteDDL = ` + "`" + `
CREATE TABLE accounts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  code TEXT NOT NULL UNIQUE,
  uid TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
  tenant TEXT NOT NULL,
  email TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'admin',
  roles TEXT NOT NULL,
  tags TEXT NOT NULL,
  scores TEXT NOT NULL,
  balance TEXT NOT NULL DEFAULT '0',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  nickname TEXT DEFAULT 'anon',
  note TEXT,
  slug TEXT GENERATED ALWAYS AS (lower(email)) VIRTUAL,
  UNIQUE (tenant, email)
);
CREATE TABLE events (name TEXT NOT NULL, n INTEGER NOT NULL);
CREATE TABLE counters (id INTEGER PRIMARY KEY AUTOINCREMENT, n INTEGER NOT NULL DEFAULT 0);
` + "`" + `

func strPtr(s string) *string { return &s }

// upperTags scans itself; Raw must not route it through the list codec.
type upperTags []string

func (u *upperTags) Scan(src any) error {
	var text string
	switch v := src.(type) {
	case string:
		text = v
	case []byte:
		text = string(v)
	}
	*u = upperTags{strings.ToUpper(text)}
	return nil
}

type rawCustomRow struct {
	ID   int       ` + "`" + `db:"id"` + "`" + `
	Tags upperTags ` + "`" + `db:"tags"` + "`" + `
	IP   net.IP    ` + "`" + `db:"ip"` + "`" + `
}

func TestSQLiteRejectsInvalidStoredList(t *testing.T) {
	c := openSQLite(t)
	if _, err := c.DB().Exec("INSERT INTO accounts (code,tenant,email,roles,tags,scores) VALUES ('x','t','a','[]','[]','[01,+7]')"); err != nil {
		t.Fatal(err)
	}
	if row, err := c.Account.FindUnique(t.Context(), query.Account.Code.Equals("x")); err == nil || !strings.Contains(err.Error(), "list scan") {
		t.Fatalf("malformed stored scores: %+v, %v", row, err)
	}
}

func TestSQLiteRawRowsBinary(t *testing.T) {
 c:=openSQLite(t)
 if _,err:=c.RawExec(t.Context(),"CREATE TABLE files(id INT, body BLOB, label TEXT); INSERT INTO files VALUES (1,x'00ff','text'),(2,x'03','two')");err!=nil{t.Fatal(err)}
 rows,err:=c.RawRows(t.Context(),"SELECT body,label FROM files ORDER BY id")
 if err!=nil || len(rows)!=2 || !reflect.DeepEqual(rows[0]["body"],[]byte{0,255}) || !reflect.DeepEqual(rows[1]["body"],[]byte{3})||rows[0]["label"]!="text"{t.Fatalf("%#v %v",rows,err)}
}

func TestSQLiteRawKeepsCustomSliceTypes(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)
	if _, err := c.Account.BulkCreate([]query.AccountCreateInput{{Tenant: "t", Email: "e", Tags: []string{"a"}}}).Do(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := client.Raw[rawCustomRow](ctx, c, "SELECT id, tags, CAST('10.0.0.1' AS BLOB) AS ip FROM accounts")
	if err != nil {
		t.Fatalf("Raw: %v", err)
	}
	if len(rows) != 1 || len(rows[0].Tags) != 1 || rows[0].Tags[0] != strings.ToUpper(` + "`" + `["a"]` + "`" + `) || string(rows[0].IP) != "10.0.0.1" {
		t.Fatalf("Raw custom types = %#v", rows)
	}
}

// TestSQLiteScansTextDateTimeColumns reads DateTime values from a column
// declared TEXT, for which modernc.org/sqlite returns strings, not time.Time.
func TestSQLiteScansTextDateTimeColumns(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "text.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ddl := strings.Replace(sqliteDDL, "created_at DATETIME", "created_at TEXT", 1)
	if ddl == sqliteDDL {
		t.Fatal("sqliteDDL no longer declares created_at DATETIME")
	}
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(` + "`" + `INSERT INTO accounts (code, tenant, email, roles, tags, scores, created_at) VALUES
		('c1', 't', 'a', '[]', '[]', '[]', '2024-05-06 07:08:09'),
		('c2', 't', 'b', '[]', '[]', '[]', '2024-05-06T07:08:09.5+02:00'),
		('c3', 't', 'c', '[]', '[]', '[]', '2024-05-06 07:08:09.25-07:00')` + "`" + `); err != nil {
		t.Fatal(err)
	}
	c := client.New(db)
	if _, err := c.Account.BulkCreate([]query.AccountCreateInput{{Tenant: "t", Email: "d"}}).Do(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := c.Account.Query().OrderBy(query.Account.Id.Asc()).Do(ctx)
	if err != nil {
		t.Fatalf("query TEXT DateTime column: %v", err)
	}
	want := []time.Time{
		time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC),
		time.Date(2024, 5, 6, 7, 8, 9, 5e8, time.FixedZone("", 2*3600)),
		time.Date(2024, 5, 6, 7, 8, 9, 25e7, time.FixedZone("", -7*3600)),
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(rows))
	}
	for i, w := range want {
		if !rows[i].CreatedAt.Equal(w) {
			t.Errorf("row %d CreatedAt = %v, want %v", i, rows[i].CreatedAt, w)
		}
	}
	if rows[3].CreatedAt.IsZero() {
		t.Errorf("default CreatedAt is zero")
	}

	type rawTimes struct {
		CreatedAt time.Time  ` + "`" + `db:"created_at"` + "`" + `
		Seen      *time.Time ` + "`" + `db:"seen"` + "`" + `
		Missing   *time.Time ` + "`" + `db:"missing"` + "`" + `
	}
	raw, err := client.Raw[rawTimes](ctx, c, "SELECT created_at, created_at AS seen, NULL AS missing FROM accounts WHERE code = 'c1'")
	if err != nil {
		t.Fatalf("Raw TEXT DateTime column: %v", err)
	}
	if len(raw) != 1 || !raw[0].CreatedAt.Equal(want[0]) || raw[0].Seen == nil || !raw[0].Seen.Equal(want[0]) || raw[0].Missing != nil {
		t.Fatalf("Raw times = %#v", raw)
	}
}

func TestSQLiteBulkCreateAllDefaultsWithConflictIgnore(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)
	n, err := c.Counter.BulkCreate([]query.CounterCreateInput{{}, {}}).OnConflictDoNothing().Do(ctx)
	if err != nil || n != 2 {
		t.Fatalf("BulkCreate all-default rows with OnConflictDoNothing = %d, %v", n, err)
	}
}

func openSQLite(t *testing.T, opts ...client.Option) *client.Client {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "test.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(sqliteDDL); err != nil {
		t.Fatal(err)
	}
	return client.New(db, opts...)
}

func TestSQLiteBulkCreateDefaultsAndLists(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)
	user := model.RoleUSER
	nick := "nick"
	tags := []string{"q\"uote", "back\\slash", "com,ma", "", "NULL"}
	n, err := c.Account.BulkCreate([]query.AccountCreateInput{
		{Tenant: "t1", Email: "A@X"},
		{Tenant: "t1", Email: "b@x", Role: &user, Nickname: &nick, Tags: tags, Roles: []model.Role{model.RoleADMIN, model.RoleUSER}, Scores: []int{1, -2}},
		{Tenant: "t2", Email: "c@x"},
	}).Do(ctx)
	if err != nil || n != 3 {
		t.Fatalf("BulkCreate = %d, %v", n, err)
	}
	rows, err := c.Account.Query().OrderBy(query.Account.Id.Asc()).Do(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	codes := map[string]bool{}
	for _, r := range rows {
		if len(r.Code) != 25 || r.Code[0] != 'c' || codes[r.Code] {
			t.Fatalf("bad cuid %q", r.Code)
		}
		codes[r.Code] = true
		if r.Uid == "" || r.Balance != "0" || r.CreatedAt.IsZero() {
			t.Fatalf("database defaults not applied: %#v", r)
		}
	}
	if rows[0].Role != model.RoleADMIN || rows[0].Nickname == nil || *rows[0].Nickname != "anon" || rows[0].Slug != "a@x" {
		t.Fatalf("row 0 = %#v", rows[0])
	}
	if rows[1].Role != model.RoleUSER || *rows[1].Nickname != "nick" {
		t.Fatalf("row 1 = %#v", rows[1])
	}
	if !reflect.DeepEqual(rows[1].Tags, tags) || !reflect.DeepEqual(rows[1].Roles, []model.Role{model.RoleADMIN, model.RoleUSER}) || !reflect.DeepEqual(rows[1].Scores, []int{1, -2}) {
		t.Fatalf("list round trip = %#v %#v %#v", rows[1].Tags, rows[1].Roles, rows[1].Scores)
	}
	if len(rows[0].Tags) != 0 {
		t.Fatalf("omitted list should be empty, got %#v", rows[0].Tags)
	}
	found, err := c.Account.Query().Where(query.Account.Tags.Equals(tags)).Do(ctx)
	if err != nil || len(found) != 1 || found[0].Id != rows[1].Id {
		t.Fatalf("list where = %#v, %v", found, err)
	}
	raw, err := client.Raw[model.Account](ctx, c, "SELECT id, tags FROM accounts WHERE id = ?", rows[1].Id)
	if err != nil || !reflect.DeepEqual(raw[0].Tags, tags) {
		t.Fatalf("Raw list scan = %#v, %v", raw, err)
	}
}

func TestSQLiteBulkCreateAboveParameterLimit(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)
	events := make([]query.EventCreateInput, 20000)
	for i := range events {
		events[i] = query.EventCreateInput{Name: "e", N: i}
	}
	if n, err := c.Event.BulkCreate(events).Do(ctx); err != nil || n != 20000 {
		t.Fatalf("BulkCreate = %d, %v", n, err)
	}
	if n, err := c.Event.BulkCreate(events).BatchSize(1000000).Do(ctx); err != nil || n != 20000 {
		t.Fatalf("BulkCreate with oversized batch = %d, %v", n, err)
	}
}

func TestSQLiteSingleRowWritesAndUpserts(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)
	if _, err := c.Event.BulkCreate([]query.EventCreateInput{{Name: "dup", N: 1}, {Name: "dup", N: 1}, {Name: "dup", N: 1}}).Do(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Event.UpdateOne(ctx, query.Event.Name.Equals("dup"), query.Event.N.Set(99)); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Event.Count(ctx, query.Event.N.Equals(99)); n != 1 {
		t.Fatalf("UpdateOne changed %d rows, want 1", n)
	}
	if _, err := c.Event.DeleteOne(ctx, query.Event.Name.Equals("dup")); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Event.Count(ctx); n != 2 {
		t.Fatalf("DeleteOne left %d rows, want 2", n)
	}

	if _, err := c.Account.BulkCreate([]query.AccountCreateInput{{Tenant: "t1", Email: "a"}, {Tenant: "t1", Email: "b"}}).Do(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Account.UpdateOne(ctx, query.Account.Tenant.Equals("t1"), query.Account.Note.Set("one")); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Account.Count(ctx, query.Account.Note.Equals(strPtr("one"))); n != 1 {
		t.Fatalf("Account UpdateOne changed %d rows, want 1", n)
	}

	where := query.Account.AND(query.Account.Tenant.Equals("t1"), query.Account.Email.Equals("b"))
	create := []query.AccountSetClause{query.Account.Tenant.Set("t1"), query.Account.Email.Set("b"), query.Account.Tags.Set([]string{"x"}), query.Account.Roles.Set(nil), query.Account.Scores.Set(nil)}
	if _, err := c.Account.UpsertOne(ctx, where, create, []query.AccountSetClause{query.Account.Note.Set("upserted")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Account.UpsertOne(ctx, where, create, nil); err != nil {
		t.Fatalf("UpsertOne DO NOTHING on existing row: %v", err)
	}
	got, err := c.Account.FindUnique(ctx, where)
	if err != nil || got == nil || got.Note == nil || *got.Note != "upserted" {
		t.Fatalf("compound upsert result = %#v, %v", got, err)
	}
	if n, _ := c.Account.Count(ctx); n != 2 {
		t.Fatalf("upserts created rows: count = %d, want 2", n)
	}

	if _, err := c.Account.DeleteMany(ctx, query.Account.NOT(query.AccountWhereClause{Field: "missing", Operator: "="})); err == nil {
		t.Fatal("NOT(unknown field) must fail instead of matching every row")
	}
	if n, _ := c.Account.Count(ctx); n != 2 {
		t.Fatalf("rows deleted by invalid where: count = %d", n)
	}

	agg, err := c.Account.AggregateWhere(ctx, []query.AccountWhereClause{query.Account.Tenant.Equals("t1")},
		query.AccountAggregateOption{Fn: "MIN", Field: query.AccountCreatedAtColumn},
		query.AccountAggregateOption{Fn: "MAX", Field: query.AccountEmailColumn})
	if err != nil || agg.Count != 2 || agg.Min["created_at"] == nil || agg.Max["email"] != "b" {
		t.Fatalf("AggregateWhere = %#v, %v", agg, err)
	}
	groups, err := c.Account.GroupByWhere(ctx, []string{query.AccountTenantColumn}, []query.AccountWhereClause{query.Account.Email.Equals("a")},
		query.AccountAggregateOption{Fn: "max", Field: query.AccountEmailColumn})
	if err != nil || len(groups) != 1 || groups[0].Group["tenant"] != "t1" || groups[0].Max["email"] != "a" {
		t.Fatalf("GroupByWhere = %#v, %v", groups, err)
	}
}

func TestSQLiteNestedTxSavepoint(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)
	errInner := errors.New("inner")
	err := c.Tx(ctx, func(tx *client.Client) error {
		if _, err := tx.Event.CreateOne(ctx, query.Event.Name.Set("outer"), query.Event.N.Set(1)); err != nil {
			return err
		}
		err := tx.Tx(ctx, func(inner *client.Client) error {
			if _, err := inner.Event.CreateOne(ctx, query.Event.Name.Set("rolled-back"), query.Event.N.Set(2)); err != nil {
				return err
			}
			return errInner
		})
		if !errors.Is(err, errInner) {
			return err
		}
		return tx.Tx(ctx, func(inner *client.Client) error {
			_, err := inner.Event.CreateOne(ctx, query.Event.Name.Set("kept"), query.Event.N.Set(3))
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := c.Event.Query().OrderBy(query.Event.N.Asc()).Do(ctx)
	if err != nil || len(events) != 2 || events[0].Name != "outer" || events[1].Name != "kept" {
		t.Fatalf("events after nested tx = %#v, %v", events, err)
	}
}

func TestSQLiteErrorHandlerAndGeneratedColumn(t *testing.T) {
	ctx := context.Background()
	var seen []error
	c := openSQLite(t, client.WithErrorHandler(func(err error) error {
		seen = append(seen, err)
		return err
	}))
	if _, err := c.Account.CreateOne(ctx, query.Account.Code.Set("same"), query.Account.Tenant.Set("t"), query.Account.Email.Set("e"), query.Account.Roles.Set(nil), query.Account.Tags.Set(nil), query.Account.Scores.Set(nil)); err != nil {
		t.Fatal(err)
	}
	_, err := c.Account.CreateOne(ctx, query.Account.Code.Set("same"), query.Account.Tenant.Set("t2"), query.Account.Email.Set("e"), query.Account.Roles.Set(nil), query.Account.Tags.Set(nil), query.Account.Scores.Set(nil))
	if err == nil || len(seen) != 1 || !errors.Is(err, seen[0]) || !strings.Contains(strings.ToLower(err.Error()), "unique") {
		t.Fatalf("duplicate CreateOne error = %v (handler saw %v)", err, seen)
	}
	if _, err := c.Account.UpdateMany(ctx, nil, query.AccountSetClause{Field: "slug", Value: "x"}); err == nil {
		t.Fatal("writing a generated column must fail")
	}
}

func TestSQLiteFastPathsNoAliasingOrRegressions(t *testing.T) {
	ctx := context.Background()
	c := openSQLite(t)

	note0, note2 := "first-note", "third-note"
	inserted, err := c.Account.BulkCreate([]query.AccountCreateInput{
		{Tenant: "t", Email: "0@x", Note: &note0, Roles: []model.Role{model.RoleADMIN}, Tags: []string{"a"}, Scores: []int{1}},
		{Tenant: "t", Email: "1@x", Note: nil, Roles: []model.Role{model.RoleUSER}, Tags: []string{"b", "c"}, Scores: []int{2, 3}},
		{Tenant: "t", Email: "2@x", Note: &note2, Roles: []model.Role{model.RoleADMIN}, Tags: []string{}, Scores: []int{}},
		{Tenant: "t", Email: "3@x", Note: nil, Roles: []model.Role{model.RoleUSER}, Tags: []string{"d"}, Scores: []int{4}},
	}).DoReturning(ctx)
	if err != nil || len(inserted) != 4 {
		t.Fatalf("BulkCreate.DoReturning = %d, %v", len(inserted), err)
	}

	// Verify hoisted scan loop + lazy slice pre-sizing never alias pointers/slices across rows.
	rows, err := c.Account.Query().OrderBy(query.Account.Email.Asc()).Take(10).Do(ctx)
	if err != nil || len(rows) != 4 {
		t.Fatalf("FindMany = %d, %v", len(rows), err)
	}
	if rows[0].Note == nil || *rows[0].Note != "first-note" || rows[1].Note != nil || rows[2].Note == nil || *rows[2].Note != "third-note" || rows[3].Note != nil {
		t.Fatalf("nullable Note aliasing/leak: %#v %#v %#v %#v", rows[0].Note, rows[1].Note, rows[2].Note, rows[3].Note)
	}
	if rows[0].Note == rows[2].Note {
		t.Fatal("rows[0].Note and rows[2].Note must not alias the same pointer")
	}
	if !reflect.DeepEqual(rows[0].Tags, []string{"a"}) || !reflect.DeepEqual(rows[1].Tags, []string{"b", "c"}) || len(rows[2].Tags) != 0 || !reflect.DeepEqual(rows[3].Tags, []string{"d"}) {
		t.Fatalf("Tags mismatch across rows: %#v", [][]string{rows[0].Tags, rows[1].Tags, rows[2].Tags, rows[3].Tags})
	}

	// FindFirst fast-path (no includes): hit and ErrNoRows miss.
	first, err := c.Account.Query().Where(query.Account.Email.Equals("1@x")).First(ctx)
	if err != nil || first == nil || first.Email != "1@x" || first.Note != nil {
		t.Fatalf("FindFirst hit = %#v, %v", first, err)
	}
	if _, err := c.Account.Query().Where(query.Account.Email.Equals("missing@x")).First(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("FindFirst miss error = %v, want sql.ErrNoRows", err)
	}

	// UpdateOne & DeleteOne unique-key predicates: hit and (nil, nil) miss.
	upd, err := c.Account.UpdateOne(ctx, query.Account.Id.Equals(rows[0].Id), query.Account.Note.Set("updated-by-pk"))
	if err != nil || upd == nil || upd.Note == nil || *upd.Note != "updated-by-pk" {
		t.Fatalf("UpdateOne by PK = %#v, %v", upd, err)
	}
	missUpd, err := c.Account.UpdateOne(ctx, query.Account.Id.Equals(999999), query.Account.Note.Set("nope"))
	if err != nil || missUpd != nil {
		t.Fatalf("UpdateOne miss by PK = %#v, %v, want (nil, nil)", missUpd, err)
	}
	del, err := c.Account.DeleteOne(ctx, query.Account.Code.Equals(rows[3].Code))
	if err != nil || del == nil || del.Id != rows[3].Id {
		t.Fatalf("DeleteOne by unique code = %#v, %v", del, err)
	}
	missDel, err := c.Account.DeleteOne(ctx, query.Account.Code.Equals("nonexistent-code"))
	if err != nil || missDel != nil {
		t.Fatalf("DeleteOne miss by unique code = %#v, %v, want (nil, nil)", missDel, err)
	}
}
`

const postgresRuntimeTestSource = `package client_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

const postgresDDL = ` + "`" + `
DROP SCHEMA IF EXISTS audit CASCADE;
DROP TABLE IF EXISTS public.accounts;
DROP TABLE IF EXISTS public.events;
DROP TYPE IF EXISTS "Role";
CREATE SCHEMA audit;
CREATE TABLE audit.excluded (key_id integer PRIMARY KEY, stored_value integer NOT NULL);
CREATE TYPE "Role" AS ENUM ('admin', 'USER');
CREATE TABLE audit.accounts (
  id integer GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  code text NOT NULL UNIQUE,
  uid uuid NOT NULL DEFAULT gen_random_uuid(),
  tenant text NOT NULL,
  email text NOT NULL,
  role "Role" NOT NULL DEFAULT 'admin',
  roles "Role"[] NOT NULL,
  tags text[] NOT NULL,
  scores integer[] NOT NULL,
  balance numeric(12,2) NOT NULL DEFAULT 0,
  created_at timestamp(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
  nickname text DEFAULT 'anon',
  note text,
  slug text GENERATED ALWAYS AS (lower(email)) STORED,
  UNIQUE (tenant, email)
);
CREATE TABLE public.accounts (decoy integer);
CREATE TABLE public.events (name text NOT NULL, n integer NOT NULL);
` + "`" + `

func strPtr(s string) *string { return &s }

func openPostgres(t *testing.T, opts ...client.Option) *client.Client {
	t.Helper()
	db, err := sql.Open("pgx", os.Getenv("GCO_TEST_POSTGRES_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(postgresDDL); err != nil {
		t.Fatal(err)
	}
	return client.New(db, append([]client.Option{client.WithDialect("postgresql")}, opts...)...)
}

func TestPostgresGeneratedClient(t *testing.T) {
	ctx := context.Background()
	var handled []error
	c := openPostgres(t, client.WithErrorHandler(func(err error) error {
		handled = append(handled, err)
		return err
	}))

	// A real table called excluded must not shadow the proposed row.
	f := query.Rollup
	bulk := c.Rollup.BulkCreate([]query.RollupCreateInput{{Id: 1, Value: 10}}).OnConflictDoNothing(query.RollupIdColumn)
	for _, want := range []int64{1, 0} {
		if n, err := bulk.Do(ctx); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	create := []query.RollupSetClause{f.Id.Set(1), f.Value.Set(20)}
	update := []query.RollupSetClause{f.Value.SetExcluded()}
	if row, err := c.Rollup.UpsertOne(ctx, f.Id.Equals(1), create, update); err != nil || row == nil || row.Value != 20 {
		t.Fatal(row, err)
	}
	create[1] = f.Value.Set(30)
	if n, err := c.Rollup.UpsertOneExec(ctx, f.Id.Equals(1), create, update); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if row, err := c.Rollup.FindUnique(ctx, f.Id.Equals(1)); err != nil || row == nil || row.Value != 30 {
		t.Fatal(row, err)
	}

	// BulkCreate with omitted defaults uses DEFAULT and client-side cuid().
	user := model.RoleUSER
	nick := "nick"
	inserted, err := c.Account.BulkCreate([]query.AccountCreateInput{
		{Tenant: "t1", Email: "A@X"},
		{Tenant: "t1", Email: "b@x", Role: &user, Nickname: &nick},
		{Tenant: "t2", Email: "c@x"},
	}).DoReturning(ctx)
	if err != nil {
		t.Fatalf("BulkCreate: %v", err)
	}
	if len(inserted) != 3 {
		t.Fatalf("inserted = %d", len(inserted))
	}
	for _, a := range inserted {
		if a.Id <= 0 || len(a.Uid) != 36 || len(a.Code) != 25 || a.Code[0] != 'c' || a.Balance != "0.00" ||
			time.Since(a.CreatedAt) > 24*time.Hour || time.Since(a.CreatedAt) < -24*time.Hour {
			t.Fatalf("defaults not applied: %#v", a)
		}
	}
	first, second := inserted[0], inserted[1]
	if first.Role != model.RoleADMIN || string(first.Role) != "admin" || first.Nickname == nil || *first.Nickname != "anon" || first.Note != nil || first.Slug != "a@x" {
		t.Fatalf("first row = %#v", first)
	}
	if second.Role != model.RoleUSER || *second.Nickname != "nick" {
		t.Fatalf("second row = %#v", second)
	}

	// The table reference is schema-qualified: public.accounts stays empty.
	if rows, err := c.RawRows(ctx, "SELECT count(*) AS n FROM audit.accounts"); err != nil || rows[0]["n"] != int64(3) {
		t.Fatalf("audit.accounts count = %#v, %v", rows, err)
	}
	if rows, err := c.RawRows(ctx, "SELECT count(*) AS n FROM public.accounts"); err != nil || rows[0]["n"] != int64(0) {
		t.Fatalf("public.accounts count = %#v, %v", rows, err)
	}

	// Scalar list round trip through PostgreSQL arrays.
	tags := []string{"q\"uote", "back\\slash", "com,ma", "{brace}", "NULL", "", " sp "}
	roles := []model.Role{model.RoleADMIN, model.RoleUSER}
	created, err := c.Account.CreateOne(ctx, query.Account.Tenant.Set("lists"), query.Account.Email.Set("l@x"),
		query.Account.Tags.Set(tags), query.Account.Roles.Set(roles), query.Account.Scores.Set([]int{1, -2, 3}))
	if err != nil {
		t.Fatalf("CreateOne lists: %v", err)
	}
	if !reflect.DeepEqual(created.Tags, tags) || !reflect.DeepEqual(created.Roles, roles) || !reflect.DeepEqual(created.Scores, []int{1, -2, 3}) {
		t.Fatalf("list round trip = %#v %#v %#v", created.Tags, created.Roles, created.Scores)
	}
	if len(created.Code) != 25 {
		t.Fatalf("CreateOne cuid = %q", created.Code)
	}
	found, err := c.Account.Query().Where(query.Account.Tags.Equals(tags), query.Account.Roles.In(roles)).Do(ctx)
	if err != nil || len(found) != 1 || found[0].Id != created.Id {
		t.Fatalf("list where = %#v, %v", found, err)
	}
	raw, err := client.Raw[model.Account](ctx, c, "SELECT id, tags, roles FROM audit.accounts WHERE id = $1", created.Id)
	if err != nil || !reflect.DeepEqual(raw[0].Tags, tags) || !reflect.DeepEqual(raw[0].Roles, roles) {
		t.Fatalf("Raw list scan = %#v, %v", raw, err)
	}

	// UpdateOne / DeleteOne touch a single row (primary key and ctid paths).
	if _, err := c.Account.UpdateOne(ctx, query.Account.Tenant.Equals("t1"), query.Account.Note.Set("one")); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Account.Count(ctx, query.Account.Note.Equals(strPtr("one"))); n != 1 {
		t.Fatalf("UpdateOne changed %d accounts, want 1", n)
	}
	if _, err := c.Event.BulkCreate([]query.EventCreateInput{{Name: "dup", N: 1}, {Name: "dup", N: 1}, {Name: "dup", N: 1}}).Do(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := c.Event.UpdateOne(ctx, query.Event.Name.Equals("dup"), query.Event.N.Set(99))
	if err != nil || updated == nil || updated.N != 99 {
		t.Fatalf("Event UpdateOne = %#v, %v", updated, err)
	}
	if n, _ := c.Event.Count(ctx, query.Event.N.Equals(99)); n != 1 {
		t.Fatalf("Event UpdateOne changed %d rows, want 1", n)
	}
	if deleted, err := c.Event.DeleteOne(ctx, query.Event.Name.Equals("dup")); err != nil || deleted == nil {
		t.Fatalf("Event DeleteOne = %#v, %v", deleted, err)
	}
	if n, _ := c.Event.Count(ctx, query.Event.Name.Equals("dup")); n != 2 {
		t.Fatalf("DeleteOne left %d rows, want 2", n)
	}

	// BulkCreate above the 65535 bind-parameter limit.
	events := make([]query.EventCreateInput, 40000)
	for i := range events {
		events[i] = query.EventCreateInput{Name: "bulk", N: i}
	}
	if n, err := c.Event.BulkCreate(events).Do(ctx); err != nil || n != 40000 {
		t.Fatalf("large BulkCreate = %d, %v", n, err)
	}
	if n, err := c.Event.BulkCreate(events).BatchSize(1000000).Do(ctx); err != nil || n != 40000 {
		t.Fatalf("large BulkCreate with oversized batch = %d, %v", n, err)
	}

	// Upsert with an empty update returns the existing row.
	existing, err := c.Account.UpsertOne(ctx, query.Account.Code.Equals(first.Code),
		[]query.AccountSetClause{query.Account.Code.Set(first.Code), query.Account.Tenant.Set("zz"), query.Account.Email.Set("zz"),
			query.Account.Roles.Set(nil), query.Account.Tags.Set(nil), query.Account.Scores.Set(nil)}, nil)
	if err != nil || existing == nil || existing.Id != first.Id || existing.Tenant != "t1" {
		t.Fatalf("UpsertOne DO NOTHING = %#v, %v", existing, err)
	}

	// Compound unique upsert.
	compound := query.Account.AND(query.Account.Tenant.Equals("t1"), query.Account.Email.Equals("b@x"))
	up, err := c.Account.UpsertOne(ctx, compound,
		[]query.AccountSetClause{query.Account.Tenant.Set("t1"), query.Account.Email.Set("b@x"),
			query.Account.Roles.Set(nil), query.Account.Tags.Set(nil), query.Account.Scores.Set(nil)},
		[]query.AccountSetClause{query.Account.Note.Set("upserted")})
	if err != nil || up == nil || up.Id != second.Id || up.Note == nil || *up.Note != "upserted" {
		t.Fatalf("compound UpsertOne = %#v, %v", up, err)
	}

	// NOT(unknown) is an error, not a match-all filter.
	before, _ := c.Account.Count(ctx)
	if _, err := c.Account.DeleteMany(ctx, query.Account.NOT(query.AccountWhereClause{Field: "missing", Operator: "="})); err == nil {
		t.Fatal("NOT(unknown field) must fail")
	}
	if after, _ := c.Account.Count(ctx); after != before || before == 0 {
		t.Fatalf("invalid where deleted rows: %d -> %d", before, after)
	}

	// MIN/MAX keep the column type.
	agg, err := c.Account.AggregateWhere(ctx, []query.AccountWhereClause{query.Account.Tenant.Equals("t1")},
		query.AccountAggregateOption{Fn: "MIN", Field: query.AccountCreatedAtColumn},
		query.AccountAggregateOption{Fn: "MAX", Field: query.AccountCreatedAtColumn},
		query.AccountAggregateOption{Fn: "MIN", Field: query.AccountBalanceColumn},
		query.AccountAggregateOption{Fn: "AVG", Field: query.AccountIdColumn})
	if err != nil || agg.Count != 2 {
		t.Fatalf("AggregateWhere = %#v, %v", agg, err)
	}
	if _, ok := agg.Min["created_at"].(time.Time); !ok {
		t.Fatalf("MIN(created_at) = %#v, want time.Time", agg.Min["created_at"])
	}
	if _, ok := agg.Max["created_at"].(time.Time); !ok {
		t.Fatalf("MAX(created_at) = %#v, want time.Time", agg.Max["created_at"])
	}
	if agg.Min["balance"] != "0.00" || agg.Avg["id"] == nil {
		t.Fatalf("aggregates = %#v", agg)
	}
	groups, err := c.Account.GroupByWhere(ctx, []string{query.AccountTenantColumn}, []query.AccountWhereClause{query.Account.Tenant.In("t1", "t2")},
		query.AccountAggregateOption{Fn: "MAX", Field: query.AccountCreatedAtColumn})
	if err != nil || len(groups) != 2 {
		t.Fatalf("GroupByWhere = %#v, %v", groups, err)
	}

	// Nested Tx uses savepoints; a failed nested statement does not abort the outer tx.
	errInner := errors.New("inner")
	handled = nil
	err = c.Tx(ctx, func(tx *client.Client) error {
		if _, err := tx.Event.CreateOne(ctx, query.Event.Name.Set("tx-outer"), query.Event.N.Set(1)); err != nil {
			return err
		}
		if err := tx.Tx(ctx, func(inner *client.Client) error {
			if _, err := inner.Event.CreateOne(ctx, query.Event.Name.Set("tx-rolled-back"), query.Event.N.Set(2)); err != nil {
				return err
			}
			return errInner
		}); !errors.Is(err, errInner) {
			return err
		}
		dupErr := tx.Tx(ctx, func(inner *client.Client) error {
			_, err := inner.Account.CreateOne(ctx, query.Account.Code.Set(first.Code), query.Account.Tenant.Set("x"), query.Account.Email.Set("x"),
				query.Account.Roles.Set(nil), query.Account.Tags.Set(nil), query.Account.Scores.Set(nil))
			return err
		})
		var pgErr *pgconn.PgError
		if !errors.As(dupErr, &pgErr) || pgErr.Code != "23505" || len(handled) != 1 {
			t.Errorf("duplicate in savepoint error = %v (handled %v)", dupErr, handled)
		}
		_, err := tx.Event.CreateOne(ctx, query.Event.Name.Set("tx-after-error"), query.Event.N.Set(3))
		return err
	})
	if err != nil {
		t.Fatalf("outer Tx: %v", err)
	}
	txEvents, err := c.Event.Query().Where(query.Event.Name.StartsWith("tx-")).OrderBy(query.Event.N.Asc()).Do(ctx)
	if err != nil || len(txEvents) != 2 || txEvents[0].Name != "tx-outer" || txEvents[1].Name != "tx-after-error" {
		t.Fatalf("events after nested tx = %#v, %v", txEvents, err)
	}

	// Generated columns are read-only.
	if _, err := c.Account.UpdateMany(ctx, nil, query.AccountSetClause{Field: "slug", Value: "x"}); err == nil || !strings.Contains(err.Error(), "generated column") {
		t.Fatalf("generated column write error = %v", err)
	}
}
`
