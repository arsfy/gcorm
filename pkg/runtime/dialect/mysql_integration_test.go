package dialect

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	gcoerr "github.com/arsfy/gcorm/pkg/runtime/errors"
)

func mysqlTestDSN() string {
	if dsn := os.Getenv("GCO_TEST_MYSQL_DSN"); dsn != "" {
		return dsn
	}
	return os.Getenv("GCORM_TEST_MYSQL_DSN")
}

// TestMySQLClassifyErrorAgainstServer runs real statements through
// go-sql-driver/mysql and checks structured error classification.
// It requires GCO_TEST_MYSQL_DSN or GCORM_TEST_MYSQL_DSN.
func TestMySQLClassifyErrorAgainstServer(t *testing.T) {
	dsn := mysqlTestDSN()
	if dsn == "" {
		t.Skip("GCO_TEST_MYSQL_DSN / GCORM_TEST_MYSQL_DSN not set")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("parse MySQL DSN: %v", err)
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	dbName := fmt.Sprintf("gco_classify_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE `" + dbName + "`"); err != nil {
		t.Fatalf("create database: %v", err)
	}
	defer admin.Exec("DROP DATABASE `" + dbName + "`")

	cfg.DBName = dbName
	db, err := sql.Open("mysql", cfg.FormatDSN())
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
	mustExec(`CREATE TABLE parent (id INT PRIMARY KEY) ENGINE=InnoDB`)
	mustExec(`CREATE TABLE item (
		id INT PRIMARY KEY,
		email VARCHAR(191),
		qty INT,
		name VARCHAR(3),
		parent_id INT,
		label VARCHAR(64) NOT NULL,
		CONSTRAINT item_email_key UNIQUE (email),
		CONSTRAINT item_qty_chk CHECK (qty >= 0),
		CONSTRAINT item_parent_fkey FOREIGN KEY (parent_id) REFERENCES parent(id)
	) ENGINE=InnoDB`)
	mustExec(`INSERT INTO parent (id) VALUES (1)`)
	mustExec(`INSERT INTO item (id, email, qty, name, parent_id, label) VALUES (1, 'a@x', 1, 'ok', 1, 'x')`)

	t.Run("signal", func(t *testing.T) {
		_, err := db.Exec(`SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'check constraint requested by user'`)
		if e, ok := err.(*mysql.MySQLError); !ok || e.Number != 1644 {
			t.Fatalf("expected ER_SIGNAL_EXCEPTION, got %v", err)
		}
		if got := (MySQL{}).ClassifyError(err); got != nil {
			t.Fatalf("ClassifyError(%v) = %v, want nil", err, got)
		}
	})

	t.Run("invalid CHECK definitions", func(t *testing.T) {
		var version string
		if err := db.QueryRow("SELECT VERSION()").Scan(&version); err != nil {
			t.Fatal(err)
		}
		for code, definition := range map[uint16]string{
			3814: "CONSTRAINT positive CHECK (id > RAND())",
			3820: "CONSTRAINT positive CHECK (id > price)",
			3822: "CONSTRAINT positive CHECK (id > 0), CONSTRAINT positive CHECK (id < 100)",
		} {
			if strings.Contains(version, "MariaDB") {
				code = map[uint16]uint16{3814: 1901, 3820: 1054, 3822: 1826}[code]
			}
			_, err := db.Exec("CREATE TABLE bad_check (id INT, " + definition + ")")
			if e, ok := err.(*mysql.MySQLError); !ok || e.Number != code {
				t.Fatalf("expected MySQL error %d, got %v", code, err)
			}
			if got := (MySQL{}).ClassifyError(err); got != nil {
				t.Fatalf("ClassifyError(%v) = %v, want nil", err, got)
			}
		}
	})

	tests := []struct {
		name string
		stmt string
		code gcoerr.ErrorCode
	}{
		{"unique", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (2, 'a@x', 1, 1, 'x')`, gcoerr.CodeUniqueViolation},
		{"foreign key", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (3, 'b@x', 1, 99, 'x')`, gcoerr.CodeForeignKeyViolation},
		{"missing required value", `INSERT INTO item (id,email,qty,parent_id) VALUES (8,'g@x',1,1)`, gcoerr.CodeNotNullViolation},
		{"not null", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (4, 'c@x', 1, 1, NULL)`, gcoerr.CodeNotNullViolation},
		{"check", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (5, 'd@x', -1, 1, 'x')`, gcoerr.CodeCheckViolation},
		{"too long", `INSERT INTO item (id, email, qty, name, parent_id, label) VALUES (6, 'e@x', 1, 'abcdef', 1, 'x')`, gcoerr.CodeDataTruncation},
		{"out of range", `INSERT INTO item (id, email, qty, parent_id, label) VALUES (7, 'f@x', 99999999999, 1, 'x')`, gcoerr.CodeNumericOutOfRange},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, execErr := db.Exec(tc.stmt)
			if execErr == nil {
				t.Fatalf("expected error from %s", tc.stmt)
			}
			got := MySQL{}.ClassifyError(execErr)
			if got == nil {
				t.Fatalf("ClassifyError(%v) = nil", execErr)
			}
			if got.Code != tc.code {
				t.Fatalf("Code = %v, want %v (%v)", got.Code, tc.code, execErr)
			}
		})
	}
}
