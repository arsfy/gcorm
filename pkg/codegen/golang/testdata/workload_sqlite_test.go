package client_test

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/query"
)

func TestSingleConflictInsertSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE book_tag (bid INTEGER, tag_id INTEGER, PRIMARY KEY(bid,tag_id))"); err != nil {
		t.Fatal(err)
	}
	c := client.New(db, client.WithDialect("sqlite"))
	b := c.BookTag.BulkCreate([]query.BookTagCreateInput{{Bid: 1, TagId: 2}}).OnConflictDoNothing("bid", "tag_id")
	for _, want := range []int64{1, 0} {
		if n, err := b.Do(t.Context()); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	if got, err := b.DoReturning(t.Context()); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if n, err := c.BookTag.BulkCreate(nil).OnConflictDoNothing("bid", "tag_id").Do(t.Context()); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestUpdateAndLargeInSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE user_exp_pending (id INTEGER PRIMARY KEY, processed BOOLEAN);
		INSERT INTO user_exp_pending VALUES (1000000, false), (1000127, false), (1000128, false)`); err != nil {
		t.Fatal(err)
	}
	c := client.New(db, client.WithDialect("sqlite"))
	f := query.UserExpPending
	ctx := t.Context()
	ids := make([]int64, 128)
	for i := range ids {
		ids[i] = 1_000_000 + int64(i)
	}
	in, notIn := f.Id.In(ids...), f.Id.NotIn(ids...)
	clear(ids)
	if n, err := c.UserExpPending.Update().Where(f.Id.Equals(1_000_127)).Set(f.Processed.Set(true)).DoMany(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	got, err := c.UserExpPending.FindMany(ctx, in, f.Processed.Equals(true))
	if err != nil || len(got) != 1 || got[0].Id != 1_000_127 {
		t.Fatal(got, err)
	}
	got, err = c.UserExpPending.FindMany(ctx, notIn)
	if err != nil || len(got) != 1 || got[0].Id != 1_000_128 {
		t.Fatal(got, err)
	}
}
