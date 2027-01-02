package dialect

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	gcoerr "github.com/arsfy/gcorm/pkg/runtime/errors"
)

type sqliteWrapper struct{ error }

func (sqliteWrapper) Error() string   { return "write failed" }
func (sqliteWrapper) Code() int       { return 5 }
func (w sqliteWrapper) Unwrap() error { return w.error }

// TestSQLiteClassifyErrorAgainstServer runs real statements through
// modernc.org/sqlite and checks structured error classification.
func TestSQLiteClassifyErrorAgainstServer(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "classify.db")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mustExec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`CREATE TABLE parent (id INTEGER PRIMARY KEY)`)
	mustExec(`CREATE TABLE item (
		id INTEGER PRIMARY KEY,
		email TEXT UNIQUE,
		qty INTEGER CHECK (qty >= 0),
		parent_id INTEGER REFERENCES parent(id),
		label TEXT NOT NULL
	)`)
	mustExec(`INSERT INTO parent (id) VALUES (1)`)
	mustExec(`INSERT INTO item (id, email, qty, parent_id, label) VALUES (1, 'a@x', 1, 1, 'ok')`)

	tests := []struct {
		name string
		stmt string
		code gcoerr.ErrorCode
	}{
		{"primary key", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (1, 'b@x', 1, 1, 'ok')`, gcoerr.CodeUniqueViolation},
		{"unique", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (2, 'a@x', 1, 1, 'ok')`, gcoerr.CodeUniqueViolation},
		{"foreign key", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (3, 'c@x', 1, 99, 'ok')`, gcoerr.CodeForeignKeyViolation},
		{"not null", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (4, 'd@x', 1, 1, NULL)`, gcoerr.CodeNotNullViolation},
		{"check", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (5, 'e@x', -1, 1, 'ok')`, gcoerr.CodeCheckViolation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, execErr := db.Exec(tc.stmt)
			if execErr == nil {
				t.Fatalf("expected error from %s", tc.stmt)
			}
			got := SQLite{}.ClassifyError(sqliteWrapper{execErr})
			if got == nil {
				t.Fatalf("ClassifyError(%v) = nil", execErr)
			}
			if got.Code != tc.code {
				t.Fatalf("Code = %v, want %v (%v)", got.Code, tc.code, execErr)
			}
		})
	}
}
