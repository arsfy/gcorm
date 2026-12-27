package migrate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

// ObjectRegistry records explicit ownership in the project's default schema.
// It contains no executable source or connection credentials.
const ObjectRegistry = sqlname.ObjectRegistry

func (g DDLGenerator) registryName() string { return g.metadataTable(ObjectRegistry) }

func (g DDLGenerator) metadataTable(name string) string {
	ns := g.RegistrySchema
	if ns == "" {
		ns = schemautil.PostgresNamespace(g.Schema)
	}
	return g.qualifiedName(ns, name)
}

func (g DDLGenerator) registryDDL() DDLStep {
	return DDLStep{SQL: "CREATE TABLE IF NOT EXISTS " + g.registryName() + ` (
  kind text NOT NULL, ns text NOT NULL, name text NOT NULL, signature text NOT NULL,
  object_oid oid NOT NULL, logical_name text NOT NULL, dependencies text NOT NULL, digest text NOT NULL,
  PRIMARY KEY (kind, ns, name, signature)
);`, SingleStatement: true}
}

// An explicit escape literal keeps backslashes intact regardless of the
// server's standard_conforming_strings setting.
func quotePostgresString(s string) string {
	if strings.Contains(s, `\`) {
		return "E" + quoteSQLString(strings.ReplaceAll(s, `\`, `\\`))
	}
	return quoteSQLString(s)
}

func dollarQuoted(body string) string {
	tag := "$gco$"
	for i := 1; strings.Contains(body, tag); i++ {
		tag = "$gco" + strconv.Itoa(i) + "$"
	}
	return tag + "\n" + body + "\n" + tag
}

type registeredObject struct {
	kind, ns, name, signature, oid, logicalName string
	deps                                        []string
	digest                                      string
}

func (o registeredObject) namespace() string {
	if o.ns == "" {
		return "current_schema()"
	}
	return quotePostgresString(o.ns)
}

func (o registeredObject) filter() string {
	return "kind=" + quotePostgresString(o.kind) + " AND ns=" + o.namespace() + " AND name=" + quotePostgresString(o.name) + " AND signature=" + quotePostgresString(o.signature)
}

func (g DDLGenerator) recordObject(o registeredObject) DDLStep {
	deps, _ := json.Marshal(o.deps)
	vals := []string{quotePostgresString(o.kind), o.namespace(), quotePostgresString(o.name), quotePostgresString(o.signature), o.oid, quotePostgresString(o.logicalName), quotePostgresString(string(deps)), quotePostgresString(o.digest)}
	sql := "INSERT INTO " + g.registryName() + " (kind, ns, name, signature, object_oid, logical_name, dependencies, digest) VALUES (" + strings.Join(vals, ", ") + ") ON CONFLICT (kind, ns, name, signature) DO UPDATE SET object_oid=EXCLUDED.object_oid, logical_name=EXCLUDED.logical_name, dependencies=EXCLUDED.dependencies, digest=EXCLUDED.digest;"
	return DDLStep{SQL: sql, SingleStatement: true}
}

func (g DDLGenerator) guardObject(o registeredObject, extra string) DDLStep {
	body := "BEGIN\n  IF NOT EXISTS (SELECT 1 FROM " + g.registryName() + " WHERE " + o.filter() + " AND object_oid=" + o.oid + extra + ") THEN\n    RAISE EXCEPTION 'gcorm ownership or object attributes changed for % %.%(%)', " + quotePostgresString(o.kind) + ", " + o.namespace() + ", " + quotePostgresString(o.name) + ", " + quotePostgresString(o.signature) + ";\n  END IF;\nEND;"
	return DDLStep{SQL: "DO " + dollarQuoted(body) + ";", SingleStatement: true}
}

func (g DDLGenerator) forgetObject(o registeredObject) DDLStep {
	return DDLStep{SQL: "DELETE FROM " + g.registryName() + " WHERE " + o.filter() + ";", SingleStatement: true}
}

var functionVolatilities = map[string]struct{ code, clause string }{
	"Volatile":  {"v", " VOLATILE"},
	"Stable":    {"s", " STABLE"},
	"Immutable": {"i", " IMMUTABLE"},
}

var functionParallelModes = map[string]struct{ code, clause string }{
	"Unsafe":     {"u", " PARALLEL UNSAFE"},
	"Restricted": {"r", " PARALLEL RESTRICTED"},
	"Safe":       {"s", " PARALLEL SAFE"},
}

func functionAttributes(f *ir.Function) string {
	attrs := functionVolatilities[f.Volatility].clause
	if f.Strict {
		attrs += " STRICT"
	}
	return attrs + functionParallelModes[f.Parallel].clause
}

// Both adoption and deployment must still see the observed execution flags.
func functionGuard(f *ir.Function) string {
	return fmt.Sprintf("p.provolatile='%s' AND p.proisstrict=%t AND p.proparallel='%s' AND (%s)=''",
		functionVolatilities[f.EffectiveVolatility()].code, f.Strict, functionParallelModes[f.EffectiveParallel()].code, pgsql.FunctionIssue)
}

func (g DDLGenerator) functionObject(f *ir.Function) registeredObject {
	reg := g.qualifiedName(f.Schema, f.DBName) + "(" + f.InputTypes() + ")"
	oid := "pg_catalog.to_regprocedure(" + quotePostgresString(reg) + ")::oid"
	// Keep the original digest for the PostgreSQL default.
	definition := []any{f.Parameters, f.Returns, f.Language, strings.TrimSpace(f.Body)}
	if v := f.EffectiveVolatility(); v != "Volatile" {
		definition = append(definition, v)
	}
	if f.Strict || f.EffectiveParallel() != "Unsafe" {
		definition = append(definition, f.Strict, f.EffectiveParallel())
	}
	data, _ := json.Marshal(definition)
	return registeredObject{kind: "function", ns: f.Schema, name: f.DBName, signature: f.InputTypes(), oid: oid, logicalName: f.Name, deps: f.DependsOn, digest: fmt.Sprintf("%x", sha256.Sum256(data))}
}

// AdoptionSteps records a live, equivalent function after explicit approval.
// Bind to the observed OID so a concurrently recreated function is not adopted.
func (g DDLGenerator) AdoptionSteps(f *ir.Function, oid int64) []DDLStep {
	obj := g.functionObject(f)
	obj.oid = fmt.Sprintf(`(SELECT p.oid FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_language l ON l.oid=p.prolang
        WHERE p.oid=%d AND p.oid=%s AND %s)`, oid, obj.oid, functionGuard(f))
	return []DDLStep{g.registryDDL(), g.recordObject(obj)}
}

// PostgreSQL keeps stored index keys and predicate membership on replacement.
// Follow registered dependsOn edges through SQL bodies, then check pg_depend
// for actual index references after any planned index drops.
func (g DDLGenerator) guardFunctionIndexes(o registeredObject) DDLStep {
	body := `DECLARE idx regclass;
BEGIN
  WITH RECURSIVE affected(object_oid, logical_name) AS (
    SELECT object_oid, logical_name FROM ` + g.registryName() + `
    WHERE kind='function' AND object_oid=` + o.oid + `
    UNION
    SELECT r.object_oid, r.logical_name FROM ` + g.registryName() + ` r
    JOIN affected a ON pg_catalog.jsonb_exists(r.dependencies::jsonb, a.logical_name)
    WHERE r.kind='function'
  )
  SELECT i.indexrelid INTO idx FROM affected a
    JOIN pg_catalog.pg_depend d ON d.refobjid=a.object_oid
    JOIN pg_catalog.pg_index i ON i.indexrelid=d.objid
    WHERE d.classid='pg_catalog.pg_class'::regclass AND d.refclassid='pg_catalog.pg_proc'::regclass
    LIMIT 1;
  IF FOUND THEN
    RAISE EXCEPTION 'drop dependent index % before changing function %', idx, ` + o.oid + `::regprocedure;
  END IF;
END;`
	return DDLStep{SQL: "DO " + dollarQuoted(body) + ";", SingleStatement: true}
}

func (g DDLGenerator) functionSteps(c Change, reverse bool) []DDLStep {
	f, old := c.NewFunction, c.OldFunction
	if reverse {
		f, old = old, f
	}
	var steps []DDLStep
	if old != nil {
		o := g.functionObject(old)
		// Recheck ownership at deploy time as well as during db push planning.
		guard := ` AND EXISTS (SELECT 1 FROM pg_catalog.pg_proc p
        JOIN pg_catalog.pg_language l ON l.oid=p.prolang
        WHERE p.oid=object_oid AND ` + functionGuard(old) + `)`
		steps = append(steps, g.guardObject(o, guard))
		if c.Type == ReplaceFunction && old.EffectiveParallel() != f.EffectiveParallel() {
			// A parallel-only change cannot invalidate stored index values.
			// ALTER also avoids reinstalling the function body.
			sameMode := *old
			sameMode.Parallel = f.Parallel
			if SameFunctionDefinition(&sameMode, f) {
				sql := "ALTER FUNCTION " + g.qualifiedName(f.Schema, f.DBName) + "(" + f.InputTypes() + ")" + functionParallelModes[f.EffectiveParallel()].clause + ";"
				return append(steps, DDLStep{SQL: sql, SingleStatement: true}, g.recordObject(g.functionObject(f)))
			}
		}
		if c.Type != RecordFunction {
			steps = append(steps, g.guardFunctionIndexes(o))
		}
		if f == nil {
			drop := "DROP FUNCTION " + g.qualifiedName(old.Schema, old.DBName) + "(" + old.InputTypes() + ");"
			return append(steps, DDLStep{SQL: drop, SingleStatement: true}, g.forgetObject(o))
		}
	}
	if c.Type != RecordFunction {
		verb := "CREATE FUNCTION "
		if old != nil {
			verb = "CREATE OR REPLACE FUNCTION "
		}
		var params []string
		for _, p := range f.Parameters {
			params = append(params, g.quoteID(p.Name)+" "+p.Type)
		}
		sql := verb + g.qualifiedName(f.Schema, f.DBName) + "(" + strings.Join(params, ", ") + ") RETURNS " + f.Returns + " LANGUAGE " + f.Language + functionAttributes(f) + " SECURITY INVOKER AS " + dollarQuoted(f.Body) + ";"
		steps = append(steps, DDLStep{SQL: sql, SingleStatement: true})
	}
	return append(steps, g.recordObject(g.functionObject(f)))
}
