package dbpush

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func TestPushSQLiteDiscardsIgnoredPragmaRestore(t *testing.T) {
	for _, name := range []string{"foreign_keys", "legacy_alter_table"} {
		t.Run(name, func(t *testing.T) {
			db, dsn := openTestSQLite(t)
			db.SetMaxOpenConns(1)
			execTriggerSQL(t, db, "PRAGMA foreign_keys = ON")
			conn, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = conn.Raw(func(c any) error {
				return c.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, key, value, _, _ string) sqlite.AuthorizerReturnCode {
					if action == sqlite.AuthPragma && key == name && value != "" && (value == "ON") == (name == "foreign_keys") {
						return sqlite.AuthorizerIgnore
					}
					return sqlite.AuthorizerOK
				})
			})
			conn.Close()
			if err != nil {
				t.Fatal(err)
			}
			_, err = Push(t.Context(), db, Options{SchemaFS: triggerFS(sqliteParentSchema("note String?", true)), DatabaseURL: dsn})
			if err == nil || !strings.Contains(err.Error(), name+" is") || db.Stats().OpenConnections != 0 {
				t.Fatalf("restore error=%v, pool=%+v", err, db.Stats())
			}
		})
	}
}

func TestPushSQLiteRebuildKeepsChildrenSequenceAndView(t *testing.T) {
	db, dsn := openTestSQLite(t)
	db.SetMaxOpenConns(1)
	execTriggerSQL(t, db, "PRAGMA foreign_keys = ON")
	original := sqliteParentSchema("note String?", true)
	pushTriggerSchema(t, db, dsn, original, false)
	execTriggerSQL(t, db, "INSERT INTO parents (id, note) VALUES (1, 'kept'), (90, 'retired')")
	execTriggerSQL(t, db, "DELETE FROM parents WHERE id = 90")
	execTriggerSQL(t, db, "INSERT INTO children (id, parent_id) VALUES (10, 1)")
	execTriggerSQL(t, db, "CREATE VIEW parent_ids AS SELECT id FROM parents")
	execTriggerSQL(t, db, `CREATE TRIGGER insert_parent_view INSTEAD OF INSERT ON parent_ids
BEGIN INSERT INTO parents (id) VALUES (NEW.id); END`)

	rebuilt := sqliteParentSchema("createdAt DateTime @default(now())", true)
	pushTriggerSchema(t, db, dsn, rebuilt, true)
	requireTriggerNoop(t, db, dsn, rebuilt)
	checkSQLiteInt(t, db, "SELECT parent_id FROM children WHERE id = 10", 1)
	checkSQLiteInt(t, db, "SELECT count(*) FROM parents WHERE created_at IS NOT NULL", 1)
	checkSQLiteInt(t, db, "SELECT id FROM parent_ids", 1)
	execTriggerSQL(t, db, "INSERT INTO parent_ids DEFAULT VALUES")
	checkSQLiteInt(t, db, "SELECT max(id) FROM parent_ids", 91)
	checkSQLiteInt(t, db, "PRAGMA foreign_keys", 1)
	checkSQLiteInt(t, db, "PRAGMA legacy_alter_table", 0)
	if _, err := db.ExecContext(t.Context(), "INSERT INTO children (id, parent_id) VALUES (11, 999)"); err == nil {
		t.Fatal("foreign keys not enforced after returning the connection")
	}
}

func TestPushSQLiteRebuildRollsBackNewForeignKeyViolations(t *testing.T) {
	db, dsn := openTestSQLite(t)
	db.SetMaxOpenConns(1)
	execTriggerSQL(t, db, "PRAGMA foreign_keys = ON")
	execTriggerSQL(t, db, "PRAGMA legacy_alter_table = ON")
	original := sqliteParentSchema("", false)
	pushTriggerSchema(t, db, dsn, original, false)
	execTriggerSQL(t, db, "INSERT INTO children (id, parent_id) VALUES (1, 999)")

	_, err := Push(t.Context(), db, Options{
		SchemaFS: triggerFS(sqliteParentSchema("", true)), DatabaseURL: dsn,
	})
	if err == nil || !strings.Contains(err.Error(), `SQLite foreign key check failed: "children"`) {
		t.Fatalf("push error = %v, want foreign key validation error", err)
	}
	checkSQLiteInt(t, db, "SELECT parent_id FROM children", 999)
	checkSQLiteInt(t, db, "SELECT count(*) FROM pragma_foreign_key_list('children')", 0)
	checkSQLiteInt(t, db, "PRAGMA foreign_keys", 1)
	checkSQLiteInt(t, db, "PRAGMA legacy_alter_table", 1)
	requireTriggerNoop(t, db, dsn, original)
}

func TestPushSQLiteRebuildRejectsBrokenViewOrTrigger(t *testing.T) {
	for _, tt := range []struct {
		name, create, timing, event, body, want string
	}{
		{
			name: "view", create: "CREATE VIEW item_notes AS SELECT note FROM items",
			want: `would break view "item_notes"`,
		},
		{
			name: "trigger", timing: "AFTER", event: "INSERT", body: "SELECT NEW.note;",
			want: "no such column: NEW.note",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, dsn := openTestSQLite(t)
			original := triggerSchema("sqlite", "", "note String?", tt.timing, tt.event, tt.body)
			pushTriggerSchema(t, db, dsn, original, false)
			if tt.create != "" {
				execTriggerSQL(t, db, tt.create)
			}
			execTriggerSQL(t, db, "INSERT INTO items (id, note) VALUES (1, 'kept')")
			rebuilt := triggerSchema("sqlite", "", "", tt.timing, tt.event, tt.body)
			_, err := Push(t.Context(), db, Options{
				SchemaFS: triggerFS(rebuilt), DatabaseURL: dsn, AllowDestructive: true,
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("push error = %v, want %q", err, tt.want)
			}
			checkSQLiteInt(t, db, "SELECT count(*) FROM items WHERE note = 'kept'", 1)
			requireTriggerNoop(t, db, dsn, original)
		})
	}
}

func TestPushSQLiteRebuildWithoutSharedColumns(t *testing.T) {
	for _, replacement := range []string{`newValue String @default("new") @map("new_value")`, `newValue String @map("new_value")`} {
		db, dsn := openTestSQLite(t)
		schema := func(column string) string {
			return fmt.Sprintf("datasource db { provider = \"sqlite\" url = \"unused\" }\nmodel Item {\n  %s\n  @@map(\"items\")\n}", column)
		}
		pushTriggerSchema(t, db, dsn, schema(`oldValue Int @map("old_value")`), false)
		execTriggerSQL(t, db, "INSERT INTO items (old_value) VALUES (7), (8)")
		_, err := Push(t.Context(), db, Options{
			SchemaFS: triggerFS(schema(replacement)), DatabaseURL: dsn, AllowDestructive: true,
		})
		if strings.Contains(replacement, "@default") {
			if err != nil {
				t.Fatal(err)
			}
			checkSQLiteInt(t, db, "SELECT count(*) FROM items WHERE new_value = 'new'", 2)
		} else {
			if err == nil || !strings.Contains(err.Error(), "NOT NULL constraint failed") {
				t.Fatalf("push error = %v, want NOT NULL constraint failure", err)
			}
			checkSQLiteInt(t, db, "SELECT sum(old_value) FROM items", 15)
		}
	}
}

func TestSQLitePushLocksExistingMetadataTableForWriting(t *testing.T) {
	db, _ := openTestSQLite(t)
	if err := ensureSchemaPushesTable(t.Context(), db, "sqlite"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := lockSQLitePush(t.Context(), tx); err != nil {
		t.Fatal(err)
	}

	_, err = db.ExecContext(t.Context(), "CREATE TABLE concurrent_writer (id INTEGER)")
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("concurrent writer returned %v, want a lock", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	execTriggerSQL(t, db, "CREATE TABLE concurrent_writer (id INTEGER)")
}

func TestPushSQLitePartialIndexPredicateSurvivesRebuild(t *testing.T) {
	db, dsn := openTestSQLite(t)
	schema := func(where, extra string) string {
		return fmt.Sprintf(`datasource db { provider = "sqlite" url = "unused" }
model Item {
  id Int @id
  label String
  %s
  @@map("items")
  @@index([label], name: "idx_label", where: %q)
}`, extra, where)
	}
	first := schema("label = 'a  b'", "note String?")
	pushTriggerSchema(t, db, dsn, first, false)
	requireTriggerNoop(t, db, dsn, first)
	execTriggerSQL(t, db, "INSERT INTO items (id, label, note) VALUES (1, 'a  b', 'note')")
	updated := schema("label = 'a b'", "note String?")
	pushTriggerSchema(t, db, dsn, updated, true)
	requireTriggerNoop(t, db, dsn, updated)
	checkPredicate := func() {
		t.Helper()
		var indexSQL string
		err := db.QueryRowContext(t.Context(), "SELECT sql FROM main.sqlite_schema WHERE name = 'idx_label'").Scan(&indexSQL)
		if err != nil || !strings.HasSuffix(indexSQL, "WHERE label = 'a b'") {
			t.Fatalf("index SQL = %q, err = %v", indexSQL, err)
		}
	}
	checkPredicate()
	rebuilt := schema("label = 'a b'", "")
	pushTriggerSchema(t, db, dsn, rebuilt, true)
	requireTriggerNoop(t, db, dsn, rebuilt)
	checkPredicate()
}

func sqliteParentSchema(extra string, foreignKey bool) string {
	var relation string
	if foreignKey {
		relation = "parent Parent @relation(fields: [parentId], references: [id], onDelete: Cascade)"
	}
	return fmt.Sprintf(`datasource db {
  provider = "sqlite"
  url = "unused"
}
model Parent {
  id Int @id @default(autoincrement())
  %s
  @@map("parents")
}
model Child {
  id Int @id
  parentId Int @map("parent_id")
  %s
  @@map("children")
}
`, extra, relation)
}

func checkSQLiteInt(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRowContext(t.Context(), query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s returned %d, error = %v, want %d", query, got, err, want)
	}
}

// TestPushSQLiteDateTimeColumnsDecodeAsTime checks DateTime columns are
// declared DATETIME, which modernc.org/sqlite decodes into time.Time.
func TestPushSQLiteDateTimeColumnsDecodeAsTime(t *testing.T) {
	db, dsn := openTestSQLite(t)
	schema := `datasource db { provider = "sqlite" url = "unused" }
model Item {
  id        Int      @id
  createdAt DateTime @default(now()) @map("created_at")
  @@map("items")
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	requireTriggerNoop(t, db, dsn, schema)
	var declared string
	if err := db.QueryRowContext(t.Context(), "SELECT type FROM pragma_table_info('items') WHERE name = 'created_at'").Scan(&declared); err != nil || declared != "DATETIME" {
		t.Fatalf("created_at declared type = %q, err = %v, want DATETIME", declared, err)
	}
	execTriggerSQL(t, db, "INSERT INTO items (id) VALUES (1)")
	var createdAt time.Time
	if err := db.QueryRowContext(t.Context(), "SELECT created_at FROM items").Scan(&createdAt); err != nil || createdAt.IsZero() {
		t.Fatalf("scan created_at into time.Time = %v, err = %v", createdAt, err)
	}
}

// TestPushSQLiteLegacyTextDateTimeColumnIsNoop checks existing TEXT DateTime
// columns are not rebuilt now that new columns are declared DATETIME.
func TestPushSQLiteLegacyTextDateTimeColumnIsNoop(t *testing.T) {
	db, dsn := openTestSQLite(t)
	execTriggerSQL(t, db, "CREATE TABLE items (id INTEGER NOT NULL PRIMARY KEY, created_at TEXT NOT NULL)")
	requireTriggerNoop(t, db, dsn, `datasource db { provider = "sqlite" url = "unused" }
model Item {
  id        Int      @id
  createdAt DateTime @map("created_at")
  @@map("items")
}`)
}

func TestPushSQLiteNativeTypesConverge(t *testing.T) {
	db, dsn := openTestSQLite(t)
	schema := `datasource db { provider = "sqlite" url = "unused" }
model Item {
  id        Int      @id
  createdAt DateTime @db.Timestamp(3) @map("created_at")
  day       DateTime @db.Date
  label     String   @db.VarChar(64)
  data      Bytes    @db.Bytes
  ref       UUID     @db.Uuid
  @@map("items")
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	requireTriggerNoop(t, db, dsn, schema)

	// Changing the @db annotation is still detected.
	changed := strings.Replace(schema, "@db.VarChar(64)", "@db.VarChar(128)", 1)
	if result := pushTriggerSchema(t, db, dsn, changed, false); result.Noop {
		t.Fatalf("native type change was not detected: %+v", result)
	}
	requireTriggerNoop(t, db, dsn, changed)
	_, err := Push(t.Context(), db, Options{SchemaFS: triggerFS(schema), DatabaseURL: dsn})
	requireEmbeddedRefusal(t, err, "AlterType items.label")
}

func TestPushSQLiteDescendingIndexConverges(t *testing.T) {
	db, dsn := openTestSQLite(t)
	schema := func(sort string) string {
		return fmt.Sprintf(`datasource db { provider = "sqlite" url = "unused" }
model Item {
  id        Int      @id
  tenant    String
  createdAt DateTime @map("created_at")
  @@map("items")
  @@index([createdAt], sort: [%[1]s], name: "idx_created")
  @@index([tenant, createdAt], sort: [Asc, %[1]s], name: "idx_tenant_created")
}`, sort)
	}
	desc := schema("Desc")
	pushTriggerSchema(t, db, dsn, desc, false)
	requireTriggerNoop(t, db, dsn, desc)
	checkSQLiteInt(t, db, `SELECT "desc" FROM pragma_index_xinfo('idx_created') WHERE "key" = 1`, 1)

	asc := schema("Asc")
	if result := pushTriggerSchema(t, db, dsn, asc, true); result.Noop {
		t.Fatalf("index sort change was not detected: %+v", result)
	}
	requireTriggerNoop(t, db, dsn, asc)
	checkSQLiteInt(t, db, `SELECT "desc" FROM pragma_index_xinfo('idx_created') WHERE "key" = 1`, 0)
}

func TestPushSQLiteEnumAndUpdatedAtIdempotent(t *testing.T) {
	db, dsn := openTestSQLite(t)
	schema := `datasource db { provider = "sqlite" url = "unused" }
enum Role {
  ADMIN @map("admin")
  MEMBER
}
model User {
  id        String   @id
  email     String   @unique
  role      Role     @default(MEMBER)
  published Boolean  @default(false)
  createdAt DateTime @default(now())
  updatedAt DateTime @updatedAt
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	requireTriggerNoop(t, db, dsn, schema)
}

func TestParseMySQLEnumValues(t *testing.T) {
	got := parseMySQLEnumValues("enum('ADMIN','MEMBER','O''Brien')")
	want := []string{"ADMIN", "MEMBER", "O'Brien"}
	if len(got) != len(want) {
		t.Fatalf("parseMySQLEnumValues = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestPushSQLitePartialUniqueRebuild(t *testing.T) {
	db, dsn := openTestSQLite(t)
	const body = `datasource db { provider="sqlite" url="unused" }
 model Item {
 id Int @id
 label String
 done Boolean
 %s
 %s
 }`
	// Create partial unique, then rebuild table while preserving it.
	partial := `@@unique([label], name:"one_open", where:"done=0")`
	for i, extra := range []string{"note String?", ""} {
		schema := fmt.Sprintf(body, partial, extra)
		pushTriggerSchema(t, db, dsn, schema, i > 0)
		requireTriggerNoop(t, db, dsn, schema)
		if i == 0 {
			execTriggerSQL(t, db, "INSERT INTO Item(id,label,done) VALUES (1,'a',1),(2,'a',1),(3,'a',0)")
		}
		if _, err := db.Exec("INSERT INTO Item(id,label,done) VALUES (4,'a',0)"); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
			t.Fatalf("expected unique violation: %v", err)
		}
	}
	// Editing the predicate rebuilds the partial unique index.
	edited := fmt.Sprintf(body, `@@unique([label], name:"one_open", where:"done=0 AND id > 0")`, "")
	pushTriggerSchema(t, db, dsn, edited, true)
	requireTriggerNoop(t, db, dsn, edited)
	if _, err := db.Exec("INSERT INTO Item(id,label,done) VALUES (4,'a',0)"); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("expected unique violation after predicate edit: %v", err)
	}
	// Removing where converts the partial unique index into a full unique constraint.
	execTriggerSQL(t, db, "DELETE FROM Item WHERE id IN (1, 2)")
	full := fmt.Sprintf(body, `@@unique([label], name:"one_open")`, "")
	pushTriggerSchema(t, db, dsn, full, true)
	requireTriggerNoop(t, db, dsn, full)
	if _, err := db.Exec("INSERT INTO Item(id,label,done) VALUES (5,'a',1)"); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("expected full unique violation after removing where: %v", err)
	}
}
