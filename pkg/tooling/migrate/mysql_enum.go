package migrate

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// An offline diff cannot know per-column MySQL attributes. Read them on
// the migration connection before MODIFY, including on the reverse path.
// The comment must be quoted for the SQL mode used when PREPARE parses it.
func (g DDLGenerator) mysqlModifyColumn(table string, f *ir.Field) string {
	def := g.columnDefForModify(f)
	prefix := "ALTER TABLE " + g.quoteID(table) + " MODIFY COLUMN "
	if f.Type != ir.FieldKindEnum {
		return prefix + def + ";"
	}
	column := columnName(f)
	head := g.quoteID(column) + " " + g.columnSQLType(f)
	tail := strings.TrimPrefix(def, head)
	// Missing metadata falls back to the static MODIFY so the server names
	// the missing table or column instead of trying to PREPARE NULL.
	return fmt.Sprintf(`SET @gco_enum_ddl = COALESCE((
  SELECT CONCAT(%s,
    IFNULL(CONCAT(' CHARACTER SET ', CHARACTER_SET_NAME, ' COLLATE ', COLLATION_NAME), ''),
    %s, ' COMMENT ',
    IF(FIND_IN_SET('NO_BACKSLASH_ESCAPES', @@SESSION.sql_mode),
      CONCAT(CHAR(39), REPLACE(COLUMN_COMMENT, CHAR(39), CHAR(39,39)), CHAR(39)),
      QUOTE(COLUMN_COMMENT)))
  FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = %s AND COLUMN_NAME = %s
), %s);
PREPARE gco_enum_modify FROM @gco_enum_ddl;
EXECUTE gco_enum_modify;
DEALLOCATE PREPARE gco_enum_modify;
SET @gco_enum_ddl = NULL;`, mysqlDDLText(prefix+head), mysqlDDLText(tail), mysqlDDLText(table), mysqlDDLText(column), mysqlDDLText(prefix+def))
}

// Avoid introducing a second layer of backslash escapes in PREPARE input.
func mysqlDDLText(s string) string {
	if strings.Contains(s, "\\") {
		return fmt.Sprintf("CONVERT(X'%x' USING utf8mb4)", s)
	}
	return quoteSQLString(s)
}
