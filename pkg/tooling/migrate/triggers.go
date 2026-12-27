package migrate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/internal/triggerddl"
)

// createTriggerSteps creates a managed trigger. On PostgreSQL its function
// lives in the table's schema.
func (g DDLGenerator) createTriggerSteps(schemaName, table string, trigger *ir.Trigger) []DDLStep {
	if trigger == nil {
		return nil
	}
	events := triggerEvents(trigger)
	for i, e := range events {
		if e == "UPDATE" && len(trigger.Columns) > 0 {
			events[i] += " OF " + strings.Join(g.quoteIDs(trigger.Columns), ", ")
		}
	}
	event := strings.Join(events, " OR ")
	header := fmt.Sprintf("CREATE TRIGGER %s %s %s ON %s FOR EACH ROW",
		g.quoteID(trigger.Name), trigger.Timing, event, g.tableRef(schemaName, table))
	switch g.Dialect {
	case "postgresql":
		if trigger.Function != "" {
			args := make([]string, len(trigger.Args))
			for i, arg := range trigger.Args {
				args[i] = quotePostgresString(arg)
			}
			sql := header + " EXECUTE FUNCTION " + g.qualifiedName(trigger.FunctionSchema, trigger.FunctionName) + "(" + strings.Join(args, ", ") + ");"
			return []DDLStep{{SQL: sql, SingleStatement: true}, g.recordObject(g.triggerObject(schemaName, table, trigger))}
		}
		name := g.qualifiedName(schemaName, triggerddl.PostgresFunctionName(table, trigger.Name)) + "()"
		function := privateTriggerFunction(name, trigger.Body)
		return []DDLStep{
			{SQL: function, SingleStatement: true},
			{SQL: header + " EXECUTE FUNCTION " + name + ";"},
		}
	case "mysql":
		return []DDLStep{{SQL: header + "\n" + triggerddl.MySQLBegin + "\n" + trigger.Body + "\nEND;", SingleStatement: true}}
	case "sqlite":
		return []DDLStep{{SQL: header + "\n" + triggerddl.SQLiteBegin + "\n" + trigger.Body + "\nEND;", SingleStatement: true}}
	}
	return nil
}

// A manually dropped inline trigger may leave its function behind. Reuse
// only the exact legacy helper. A name alone never authorizes a replacement.
func privateTriggerFunction(name, body string) string {
	digest := sha256.Sum256([]byte("\n" + body + "\n"))
	block := fmt.Sprintf(`DECLARE existing oid := pg_catalog.to_regprocedure(%[1]s);
BEGIN
  IF existing IS NULL THEN
    CREATE FUNCTION %[2]s RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS %[3]s;
  ELSIF NOT EXISTS (
    SELECT 1 FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_language l ON l.oid=p.prolang
    WHERE p.oid=existing AND %[4]s
      AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc,'UTF8')),'hex')='%[5]x'
      AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgfoid=p.oid)
  ) THEN
    RAISE EXCEPTION 'refusing to reuse conflicting trigger function %%', %[1]s;
  END IF;
END;`, quotePostgresString(name), name, dollarQuoted(body), pgsql.PrivateTriggerFunction, digest)
	return "DO " + dollarQuoted(block) + ";"
}

// Recheck that a previously generated migration still targets the inline
// helper attached to this trigger. An unrelated replacement must survive.
func (g DDLGenerator) guardPrivateTrigger(c Change) DDLStep {
	table := quotePostgresString(g.tableRef(c.Schema, c.Model))
	fn := quotePostgresString(g.qualifiedName(c.Schema, triggerddl.PostgresFunctionName(c.Model, c.Field)) + "()")
	body := fmt.Sprintf(`BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_catalog.pg_trigger t
    JOIN pg_catalog.pg_proc p ON p.oid=t.tgfoid
    JOIN pg_catalog.pg_language l ON l.oid=p.prolang
    WHERE t.tgrelid=pg_catalog.to_regclass(%[1]s) AND t.tgname=%[2]s AND NOT t.tgisinternal
      AND t.tgnargs=0 AND p.oid=pg_catalog.to_regprocedure(%[3]s) AND %[4]s
  ) THEN
    RAISE EXCEPTION 'inline trigger ownership changed for %%.%%', %[1]s, %[2]s;
  END IF;
END;`, table, quotePostgresString(c.Field), fn, pgsql.PrivateTriggerFunction)
	return DDLStep{SQL: "DO " + dollarQuoted(body) + ";", SingleStatement: true}
}

func triggerEvents(t *ir.Trigger) []string {
	if len(t.Events) == 0 {
		return []string{t.Event}
	}
	var out []string
	for _, e := range []string{"INSERT", "DELETE", "UPDATE"} {
		if slices.Contains(t.Events, e) {
			out = append(out, e)
		}
	}
	return out
}

// TriggerDefinitionsEqual compares a live trigger and a declaration with
// columns resolved to their database names. Used for explicit adoption.
func TriggerDefinitionsEqual(m *ir.Model, live, target *ir.Trigger) bool {
	return triggersEqual(live, normalizedTrigger(m, target))
}

func (g DDLGenerator) triggerObject(schema, table string, t *ir.Trigger) registeredObject {
	oid := "(SELECT oid FROM pg_catalog.pg_trigger WHERE tgrelid=pg_catalog.to_regclass(" + quotePostgresString(g.tableRef(schema, table)) + ") AND tgname=" + quotePostgresString(t.Name) + " AND NOT tgisinternal)"
	data, _ := json.Marshal([]any{t.Timing, triggerEvents(t), t.Columns, t.FunctionSchema, t.FunctionName, t.Args})
	return registeredObject{kind: "trigger", ns: schema, name: t.Name, signature: table, oid: oid, logicalName: t.Function, digest: fmt.Sprintf("%x", sha256.Sum256(data))}
}

func (g DDLGenerator) TriggerAdoptionSteps(m *ir.Model, t *ir.Trigger, oid int64) []DDLStep {
	o := g.triggerObject(m.Schema, m.TableName(), normalizedTrigger(m, t))
	o.oid = fmt.Sprintf("(SELECT %d::oid WHERE %s=%d)", oid, o.oid, oid)
	return []DDLStep{g.registryDDL(), g.recordObject(o)}
}

// CREATE OR REPLACE TRIGGER can preserve the trigger OID. The registry
// digest detects drift seen during live planning, while the catalog check
// also protects a script generated before a binding was changed.
func (g DDLGenerator) guardTrigger(o registeredObject, t *ir.Trigger) DDLStep {
	flags := 1 // FOR EACH ROW
	if t.Timing == "BEFORE" {
		flags |= 2
	}
	for _, event := range triggerEvents(t) {
		switch event {
		case "INSERT":
			flags |= 4
		case "DELETE":
			flags |= 8
		case "UPDATE":
			flags |= 16
		}
	}
	var args strings.Builder
	for _, arg := range t.Args {
		args.WriteString(arg)
		args.WriteByte(0)
	}
	sortedCols := slices.Clone(t.Columns)
	slices.Sort(sortedCols)
	columns := make([]string, len(sortedCols))
	for i, col := range sortedCols {
		columns[i] = quotePostgresString(col)
	}
	fn := g.qualifiedName(t.FunctionSchema, t.FunctionName) + "()"
	extra := fmt.Sprintf(` AND digest=%s AND EXISTS (
    SELECT 1 FROM pg_catalog.pg_trigger t
    WHERE t.oid=object_oid AND t.tgparentid=0 AND t.tgfoid=pg_catalog.to_regprocedure(%s)
      AND t.tgtype=%d AND t.tgnargs=%d AND t.tgargs=pg_catalog.decode('%x','hex')
      AND t.tgqual IS NULL AND t.tgconstraint=0 AND t.tgoldtable IS NULL AND t.tgnewtable IS NULL
      AND ARRAY(SELECT a.attname::text FROM pg_catalog.unnest(t.tgattr::int2[]) u(num)
                JOIN pg_catalog.pg_attribute a ON a.attrelid=t.tgrelid AND a.attnum=u.num
                ORDER BY a.attname) = ARRAY[%s]::text[])`, quotePostgresString(o.digest), quotePostgresString(fn), flags, len(t.Args), args.String(), strings.Join(columns, ", "))
	return g.guardObject(o, extra)
}

func (g DDLGenerator) dropTriggerSteps(c Change) []DDLStep {
	if c.Trigger == nil || c.Trigger.Function == "" {
		drop := DDLStep{SQL: g.dropTriggerSQL(c.Schema, c.Model, c.Field)}
		if g.Dialect == "postgresql" {
			return []DDLStep{g.guardPrivateTrigger(c), drop}
		}
		return []DDLStep{drop}
	}
	o := g.triggerObject(c.Schema, c.Model, c.Trigger)
	sql := "DROP TRIGGER " + g.quoteID(c.Field) + " ON " + g.tableRef(c.Schema, c.Model) + ";"
	return []DDLStep{g.guardTrigger(o, c.Trigger), {SQL: sql, SingleStatement: true}, g.forgetObject(o)}
}

func (g DDLGenerator) dropTriggerSQL(schemaName, table, name string) string {
	sql := "DROP TRIGGER IF EXISTS " + g.quoteID(name)
	switch g.Dialect {
	case "postgresql":
		sql += " ON " + g.tableRef(schemaName, table) + ";\nDROP FUNCTION IF EXISTS " + g.qualifiedName(schemaName, triggerddl.PostgresFunctionName(table, name)) + "()"
	case "sqlite":
		sql = "DROP TRIGGER IF EXISTS main." + g.quoteID(name)
	}
	return sql + ";"
}

func (g DDLGenerator) scriptSQL(step DDLStep) string {
	if g.Dialect != "mysql" || !step.SingleStatement {
		return step.SQL
	}
	delimiter := "//"
	for n := 1; strings.Contains(step.SQL, delimiter); n++ {
		delimiter = "~gco" + strconv.Itoa(n) + "~"
	}
	return "DELIMITER " + delimiter + "\n" + strings.TrimSuffix(step.SQL, ";") + delimiter + "\nDELIMITER ;"
}

func (g DDLGenerator) sqliteRebuildTriggers(cs *Changeset, tables map[string]bool) []DDLStep {
	if cs.Old == nil || len(tables) == 0 {
		return nil
	}
	dropping := make(map[string]bool)
	for _, change := range cs.Changes {
		if change.Type == DropTrigger {
			dropping[change.Field] = true
		}
	}

	// SQLite drops triggers attached to the replaced table. Other triggers
	// and views retain their references with legacy_alter_table enabled.
	var restore []DDLStep
	for _, model := range cs.Old.Models {
		if !tables[model.TableName()] {
			continue
		}
		for _, trigger := range model.Triggers {
			if !dropping[trigger.Name] {
				restore = append(restore, g.createTriggerSteps("", model.TableName(), normalizedTrigger(model, trigger))...)
			}
		}
	}
	for _, trigger := range cs.Old.UnmanagedTriggers {
		if tables[trigger.Table] {
			sql := strings.TrimSuffix(strings.TrimSpace(trigger.SQL), ";") + ";"
			restore = append(restore, DDLStep{SQL: sql, SingleStatement: true})
		}
	}
	return restore
}

// normalizedTrigger returns trigger with its UPDATE OF columns resolved from
// field names to column names of model, ready for comparison and DDL.
func normalizedTrigger(model *ir.Model, trigger *ir.Trigger) *ir.Trigger {
	if trigger == nil || len(trigger.Columns) == 0 {
		return trigger
	}
	clone := *trigger
	clone.Columns = normalizeFieldNames(model, trigger.Columns)
	return &clone
}

// triggersEqual compares normalized triggers. The UPDATE OF column list is a
// set: its order does not change when the trigger fires.
func triggersEqual(a, b *ir.Trigger) bool {
	if a.Name != b.Name || a.Timing != b.Timing || !slices.Equal(triggerEvents(a), triggerEvents(b)) || a.FunctionName != b.FunctionName || a.FunctionSchema != b.FunctionSchema || !slices.Equal(a.Args, b.Args) || a.Body != b.Body || a.NeedsReplacement != b.NeedsReplacement {
		return false
	}
	ac, bc := slices.Clone(a.Columns), slices.Clone(b.Columns)
	slices.Sort(ac)
	slices.Sort(bc)
	return slices.Equal(ac, bc)
}
