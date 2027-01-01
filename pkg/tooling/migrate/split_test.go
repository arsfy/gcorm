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
