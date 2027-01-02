package migrate

import (
	"strings"
	"testing"
)

func TestSQLiteMigrationTriggerScript(t *testing.T) {
	for _, prefix := range []string{"CREATE TRIGGER", "CREATE\n  TRIGGER", "create TEMP trigger", "CREATE /* split */ TEMPORARY TRIGGER"} {
		t.Run(prefix, func(t *testing.T) {
			db := openSQLiteMigrationDB(t)
			script := `CREATE TABLE source (v INTEGER);
CREATE TABLE audit ([v;out] TEXT);
` + prefix + ` [test;trigger] AFTER INSERT ON source BEGIN
  INSERT INTO audit VALUES (CASE WHEN NEW.v = 1 THEN CASE WHEN 1 THEN 'a;END' END ELSE 'b' END);
  -- END; BEGIN
  INSERT INTO audit VALUES ('tail\');
  /* CASE END; */ END;
INSERT INTO source VALUES (1);`
			if err := applyMigrationSQL(t.Context(), db, "sqlite", script); err != nil {
				t.Fatal(err)
			}
			checkSQLiteMigrationString(t, db, "SELECT group_concat([v;out], ',') FROM audit", "a;END,tail\\")
		})
	}
}

func TestMySQLMigrateQuotedScript(t *testing.T) {
	db, _, _ := openTestMySQLMigrationDB(t)
	db.SetMaxOpenConns(1)
	const table = "`a;``b`"
	script := "CREATE TABLE " + table + " (v VARCHAR(80));\n" +
		`CREATE TABLE audit (v VARCHAR(80));
DELIMITER ~gco1~
CREATE TRIGGER audit_insert AFTER INSERT ON ` + table + ` FOR EACH ROW
__gco_trigger: BEGIN
  INSERT INTO audit VALUES (NEW.v);
  INSERT INTO audit VALUES ("it\"s; //");
END~gco1~
DELIMITER ;
# skip ';'
INSERT INTO ` + table + ` VALUES ('it\'s; ok');`
	if _, err := Deploy(t.Context(), db, "mysql", singleMigrationDir(t, script)); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow("SELECT GROUP_CONCAT(v ORDER BY v SEPARATOR '|') FROM audit").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "it's; ok") || !strings.Contains(got, "it\"s; //") {
		t.Fatalf("unexpected trigger output %q", got)
	}
}

func TestMySQLMigrateModesAndComments(t *testing.T) {
	db, _, _ := openTestMySQLMigrationDB(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("SET SESSION sql_mode='NO_BACKSLASH_ESCAPES'"); err != nil {
		t.Fatal(err)
	}
	const script = `/* ordinary */ /*!50000 CREATE TABLE probe(v VARCHAR(80)) */;
INSERT INTO probe VALUES ('tail\');
/*!50000 INSERT INTO probe VALUES ('one;two') */;
/*!99999 INSERT INTO probe VALUES ('not for this version') */;
INSERT INTO probe /*!50000 (v) */ VALUES ('inline');
SET SESSION sql_mode='';
INSERT INTO probe VALUES ('it\'s; ok');
/*!50000 SET SESSION sql_mode='ANSI_QUOTES' */;
CREATE TABLE other ("col\" INT);
INSERT INTO other VALUES (7);
SET SESSION sql_mode='NO_BACKSLASH_ESCAPES';
INSERT INTO probe VALUES ('last\');
INSERT INTO probe VALUES ('done');`
	if _, err := Deploy(t.Context(), db, "mysql", singleMigrationDir(t, script)); err != nil {
		t.Fatal(err)
	}
	var got string
	var n int
	err := db.QueryRow("SELECT GROUP_CONCAT(v ORDER BY v SEPARATOR '|'), (SELECT * FROM other) FROM probe").Scan(&got, &n)
	if err != nil || got != `done|inline|it's; ok|last\|one;two|tail\` || n != 7 {
		t.Fatal(got, n, err)
	}
}

func FuzzSplitSQLStatements(f *testing.F) {
	for _, seed := range []string{
		unicodeEmptyScript,
		"SELECT 'one;two'; SELECT 2;",
		"CREATE TEMP TRIGGER t AFTER INSERT ON x BEGIN SELECT CASE WHEN 1 THEN 2 END; END;",
		"DELIMITER //\nCREATE TRIGGER t BEFORE UPDATE ON x FOR EACH ROW BEGIN SET @x=1; END//\nDELIMITER ;",
		"/*!80000 SET @x='a;b' */; /*", "'it\\'s; ok'", "/* + */", "\x00",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, script string) {
		for _, s := range []sqlSplitter{
			{script: script}, {script: script, mysql: true}, {script: script, mysql: true, noBackslash: true, ansiQuotes: true},
		} {
			for len(s.script) > 0 {
				before := s.script
				stmt, ok := s.next()
				if !ok && s.script != "" || ok && stmt == "" {
					t.Fatalf("unexpected end of script %q, remainder %q", before, s.script)
				}
				if len(s.script) >= len(before) || !strings.Contains(before[:len(before)-len(s.script)], stmt) {
					t.Fatalf("splitter failed to consume a statement from %q", before)
				}
			}
		}
	})
}

func TestSQLiteUnicodeEmptyStatements(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	if _, err := Deploy(t.Context(), db, "sqlite", singleMigrationDir(t, unicodeEmptyScript)); err != nil {
		t.Fatal(err)
	}
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM probe", "2")
}

const unicodeEmptyScript = "CREATE TABLE probe(v INT); INSERT INTO probe VALUES (1);\u00a0;\u3000; INSERT INTO probe VALUES (2);"

func TestMySQLMigrateUnicodeEmptyStatements(t *testing.T) {
	db, _, _ := openTestMySQLMigrationDB(t)
	if _, err := Deploy(t.Context(), db, "mysql", singleMigrationDir(t, unicodeEmptyScript)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM probe").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestMySQLMigrateANSIQuotesWithoutBackslash(t *testing.T) {
	db, _, _ := openTestMySQLMigrationDB(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("SET SESSION sql_mode='ANSI_QUOTES'"); err != nil {
		t.Fatal(err)
	}
	const script = `CREATE TABLE probe ("v;-- ""x" VARCHAR(80));
SET SESSION sql_mode='';
INSERT INTO probe VALUES ("first;-- ""text""");
SET SESSION sql_mode='ANSI_QUOTES';
INSERT INTO probe ("v;-- ""x") VALUES ('second');`
	if _, err := Deploy(t.Context(), db, "mysql", singleMigrationDir(t, script)); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow("SELECT GROUP_CONCAT(`v;-- \"x` ORDER BY 1) FROM probe").Scan(&got); err != nil || got != `first;-- "text",second` {
		t.Fatalf("values = %q, err=%v", got, err)
	}
}

func TestMySQLRollbackComments(t *testing.T) {
	for _, s := range []string{"ROLLBACK -- done", "ROLLBACK # done", "ROLLBACK/*x*/WORK AND CHAIN /* end */"} {
		if !mysqlEndsTransaction(s) {
			t.Error(s)
		}
	}
	for _, s := range []string{"ROLLBACK -- done\nTO s", "ROLLBACK /*! TO s */", "ROLLBACK /*x*/ TO SAVEPOINT s"} {
		if mysqlEndsTransaction(s) {
			t.Error(s)
		}
	}
}
