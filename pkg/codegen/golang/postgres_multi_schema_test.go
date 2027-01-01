package golang

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arsfy/gcorm/internal/schemasource"
	"github.com/arsfy/gcorm/pkg/tooling/dbpush"
	"github.com/arsfy/gcorm/testdata/multischema"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var postgresMultiSchemaClientSeq atomic.Int64

func TestGeneratedClientPostgresMultiSchema(t *testing.T) {
	raw := os.Getenv("GCO_TEST_POSTGRES_URL")
	if raw == "" {
		raw = os.Getenv("GCORM_TEST_POSTGRES_URL")
	}
	if raw == "" {
		t.Skip("GCO_TEST_POSTGRES_URL not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("gco_client_%d_%d", time.Now().UnixNano(), postgresMultiSchemaClientSeq.Add(1))
	params := u.Query()
	params.Set("search_path", base)
	u.RawQuery = params.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer func() {
		if _, err := db.Exec("DROP SCHEMA IF EXISTS " + base + "_aux, " + base + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	files := multischema.Project(t, base)
	if _, err := dbpush.Push(t.Context(), db, dbpush.Options{SchemaFS: files, DatabaseURL: u.String()}); err != nil {
		t.Fatal(err)
	}
	project, err := schemasource.FS(files, ".", []string{"main.gcorm", "sql.gcorm"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCO_MULTI_SCHEMA_CLIENT_URL", u.String())
	testGeneratedClientFiles(t, project.Schema, map[string]string{"multi_schema_test.go": multiSchemaRuntimeTest})
}

const multiSchemaRuntimeTest = `package client_test

import (
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/query"
)

func TestMultiSchemaWrites(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("pgx", os.Getenv("GCO_MULTI_SCHEMA_CLIENT_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := client.New(db, client.WithDialect("postgresql"))

	if _, ok := reflect.TypeFor[query.ImportRowCreateInput]().FieldByName("Id"); ok {
		t.Fatal("ALWAYS exposed as input")
	}
	if _, ok := reflect.TypeOf(query.ImportRow.Id).MethodByName("Set"); ok {
		t.Fatal("ALWAYS exposes Set")
	}
	if typ := reflect.TypeFor[query.SampleWhereUniqueInput](); typ.NumField() != 1 || typ.Field(0).Name != "Id" {
		t.Fatalf("unexpected global selectors: %+v", reflect.VisibleFields(typ))
	}
	one, err := c.ImportRow.CreateOne(ctx, query.ImportRow.Slot.Set(7), query.ImportRow.SourceKey.Set(11))
	if err != nil || one.Id <= 0 {
		t.Fatal(one, err)
	}
	found, err := c.ImportRow.FindUnique(ctx, query.ImportRow.Id.Equals(one.Id))
	if err != nil || found.SourceKey != 11 {
		t.Fatal(found, err)
	}
	rows, err := c.ImportRow.BulkCreate([]query.ImportRowCreateInput{{Slot: 7, SourceKey: 12}, {Slot: 8, SourceKey: 13}}).DoReturning(ctx)
	if err != nil || len(rows) != 2 || rows[0].Id == rows[1].Id || rows[0].Id <= 0 || rows[1].Id <= 0 {
		t.Fatal(rows, err)
	}
	invalid := query.ImportRowSetClause{Field: "id", Value: int64(999)}
	if _, err := c.ImportRow.CreateOne(ctx, invalid, query.ImportRow.Slot.Set(7), query.ImportRow.SourceKey.Set(14)); err == nil || !strings.Contains(err.Error(), "generated column") {
		t.Fatal(err)
	}
	if _, err := c.ImportRow.UpdateMany(ctx, nil, invalid); err == nil {
		t.Fatal("ALWAYS update accepted")
	}
	manual, err := c.TreeNode.CreateOne(ctx, query.TreeNode.Id.Set(32), query.TreeNode.Kind.Set("root"), query.TreeNode.Encoding.Set("plain"))
	if err != nil || manual.Id != 32 {
		t.Fatal(manual, err)
	}
	if _, err := c.Dataset.CreateOne(ctx, query.Dataset.DatasetId.Set(7)); err != nil {
		t.Fatal(err)
	}
	slot := int64(42)
	create := []query.SampleSetClause{query.Sample.DatasetId.Set(7), query.Sample.Kind.Set("secondary")}
	for _, target := range []query.SampleWhereClause{
		query.Sample.AND(query.Sample.DatasetId.Equals(7), query.Sample.Slot.Equals(&slot)),
		query.Sample.AND(query.Sample.Slot.Equals(&slot), query.Sample.DatasetId.Equals(7)),
	} {
		if _, err := c.Sample.UpsertOne(ctx, target, create, nil); err == nil || !strings.Contains(err.Error(), "missing conflict column slot") {
			t.Fatal(err)
		}
		if _, err := c.Sample.UpsertOne(ctx, target, append(create, query.Sample.Slot.Set(slot)), nil); err == nil || !strings.Contains(err.Error(), "global unique key") {
			t.Fatal(err)
		}
	}
	id := query.Sample.Id.Equals(900)
	if item, err := c.Sample.UpsertOne(ctx, id, append(create, query.Sample.Id.Set(900)), nil); err != nil || item.Id != 900 {
		t.Fatal(item, err)
	}
	primary := query.SampleCreateInput{DatasetId: 7, Slot: &slot, Kind: "primary"}
	other := query.SampleCreateInput{DatasetId: 7, Slot: &slot, Kind: "secondary"}
	if n, err := c.Sample.BulkCreate([]query.SampleCreateInput{primary, other, other}).Do(ctx); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	_, err = c.Sample.BulkCreate([]query.SampleCreateInput{primary}).Do(ctx)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "one_active_sample" {
		t.Fatal(err)
	}
	if _, err := c.SourceA.CreateOne(ctx, query.SourceA.AKey.Set(17), query.SourceA.Payload.Set("hello")); err != nil {
		t.Fatal(err)
	}
	audits, err := c.Audit.Query().Where(query.Audit.SourceId.Equals(17)).Do(ctx)
	if err != nil || len(audits) != 1 || audits[0].SourceTable != "source_a" || audits[0].Op != "INSERT" {
		t.Fatal(audits, err)
	}
	state, err := c.RunState.FindUnique(ctx, query.RunState.Singleton.Equals(true))
	if err != nil || state.Revision != 0 {
		t.Fatal(state, err)
	}
}
`
