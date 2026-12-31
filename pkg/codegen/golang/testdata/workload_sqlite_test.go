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
