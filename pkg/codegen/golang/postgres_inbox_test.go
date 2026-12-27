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
	"github.com/arsfy/gcorm/testdata/inbox"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var postgresInboxClientSeq atomic.Int64

func TestGeneratedClientPostgresInbox(t *testing.T) {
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
	base := fmt.Sprintf("gco_client_%d_%d", time.Now().UnixNano(), postgresInboxClientSeq.Add(1))
	params := u.Query()
	params.Set("search_path", base)
	u.RawQuery = params.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer func() {
		if _, err := db.Exec("DROP SCHEMA IF EXISTS " + base + "_inbox, " + base + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	files := inbox.Project(t, base)
	if _, err := dbpush.Push(t.Context(), db, dbpush.Options{SchemaFS: files, DatabaseURL: u.String()}); err != nil {
		t.Fatal(err)
	}
	project, err := schemasource.FS(files, ".", []string{"main.gcorm", "sql.gcorm"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCO_INBOX_CLIENT_URL", u.String())
	testGeneratedClientFiles(t, project.Schema, map[string]string{"inbox_test.go": inboxRuntimeTest})
}

const inboxRuntimeTest = `package client_test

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

func TestInboxWrites(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("pgx", os.Getenv("GCO_INBOX_CLIENT_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := client.New(db, client.WithDialect("postgresql"))

	if _, ok := reflect.TypeFor[query.OutboxCreateInput]().FieldByName("Id"); ok {
		t.Fatal("ALWAYS exposed as input")
	}
	if _, ok := reflect.TypeOf(query.Outbox.Id).MethodByName("Set"); ok {
		t.Fatal("ALWAYS exposes Set")
	}
	if typ := reflect.TypeFor[query.NotificationWhereUniqueInput](); typ.NumField() != 1 || typ.Field(0).Name != "Id" {
		t.Fatalf("unexpected global selectors: %+v", reflect.VisibleFields(typ))
	}
	one, err := c.Outbox.CreateOne(ctx, query.Outbox.Bid.Set(7), query.Outbox.ChapterId.Set(11))
	if err != nil || one.Id <= 0 {
		t.Fatal(one, err)
	}
	found, err := c.Outbox.FindUnique(ctx, query.Outbox.Id.Equals(one.Id))
	if err != nil || found.ChapterId != 11 {
		t.Fatal(found, err)
	}
	rows, err := c.Outbox.BulkCreate([]query.OutboxCreateInput{{Bid: 7, ChapterId: 12}, {Bid: 8, ChapterId: 13}}).DoReturning(ctx)
	if err != nil || len(rows) != 2 || rows[0].Id == rows[1].Id || rows[0].Id <= 0 || rows[1].Id <= 0 {
		t.Fatal(rows, err)
	}
	invalid := query.OutboxSetClause{Field: "id", Value: int64(999)}
	if _, err := c.Outbox.CreateOne(ctx, invalid, query.Outbox.Bid.Set(7), query.Outbox.ChapterId.Set(14)); err == nil || !strings.Contains(err.Error(), "generated column") {
		t.Fatal(err)
	}
	if _, err := c.Outbox.UpdateMany(ctx, nil, invalid); err == nil {
		t.Fatal("ALWAYS update accepted")
	}
	manual, err := c.Broadcast.CreateOne(ctx, query.Broadcast.Id.Set(32), query.Broadcast.Kind.Set("announcement"), query.Broadcast.Audience.Set("all"))
	if err != nil || manual.Id != 32 {
		t.Fatal(manual, err)
	}
	if _, err := c.User.CreateOne(ctx, query.User.Uid.Set(7)); err != nil {
		t.Fatal(err)
	}
	bid := int64(42)
	create := []query.NotificationSetClause{query.Notification.Uid.Set(7), query.Notification.Kind.Set("post_reply")}
	for _, target := range []query.NotificationWhereClause{
		query.Notification.AND(query.Notification.Uid.Equals(7), query.Notification.Bid.Equals(&bid)),
		query.Notification.AND(query.Notification.Bid.Equals(&bid), query.Notification.Uid.Equals(7)),
	} {
		if _, err := c.Notification.UpsertOne(ctx, target, create, nil); err == nil || !strings.Contains(err.Error(), "global unique key") {
			t.Fatal(err)
		}
	}
	id := query.Notification.Id.Equals(900)
	if item, err := c.Notification.UpsertOne(ctx, id, append(create, query.Notification.Id.Set(900)), nil); err != nil || item.Id != 900 {
		t.Fatal(item, err)
	}
	update := query.NotificationCreateInput{Uid: 7, Bid: &bid, Kind: "comic_update"}
	other := query.NotificationCreateInput{Uid: 7, Bid: &bid, Kind: "post_reply"}
	if n, err := c.Notification.BulkCreate([]query.NotificationCreateInput{update, other, other}).Do(ctx); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	_, err = c.Notification.BulkCreate([]query.NotificationCreateInput{update}).Do(ctx)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "one_open_book" {
		t.Fatal(err)
	}
	if _, err := c.Comment.CreateOne(ctx, query.Comment.Cid.Set(17), query.Comment.Content.Set("hello")); err != nil {
		t.Fatal(err)
	}
	audits, err := c.Audit.Query().Where(query.Audit.SourceId.Equals(17)).Do(ctx)
	if err != nil || len(audits) != 1 || audits[0].SourceTable != "comment" || audits[0].Op != "INSERT" {
		t.Fatal(audits, err)
	}
	clock, err := c.Clock.FindUnique(ctx, query.Clock.Singleton.Equals(true))
	if err != nil || clock.Revision != 0 {
		t.Fatal(clock, err)
	}
}
`
