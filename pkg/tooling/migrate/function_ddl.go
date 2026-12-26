package migrate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// ObjectRegistry records explicit ownership in the project's default schema.
// It contains no executable source or connection credentials.
const ObjectRegistry = "__gco_objects"

func (g DDLGenerator) registryName() string { return g.metadataTable(ObjectRegistry) }

func (g DDLGenerator) metadataTable(name string) string {
	ns := g.RegistrySchema
	if ns == "" && g.Schema != nil && g.Schema.Datasource != nil {
		ns = g.Schema.Datasource.Schema
		if ns == "" && len(g.Schema.Datasource.Schemas) == 1 {
			ns = g.Schema.Datasource.Schemas[0]
		}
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
	return quoteSQLString(o.ns)
}

func (o registeredObject) filter() string {
	return "kind=" + quoteSQLString(o.kind) + " AND ns=" + o.namespace() + " AND name=" + quoteSQLString(o.name) + " AND signature=" + quoteSQLString(o.signature)
}

func (g DDLGenerator) recordObject(o registeredObject) DDLStep {
	deps, _ := json.Marshal(o.deps)
	vals := []string{quoteSQLString(o.kind), o.namespace(), quoteSQLString(o.name), quoteSQLString(o.signature), o.oid, quoteSQLString(o.logicalName), quoteSQLString(string(deps)), quoteSQLString(o.digest)}
	sql := "INSERT INTO " + g.registryName() + " (kind, ns, name, signature, object_oid, logical_name, dependencies, digest) VALUES (" + strings.Join(vals, ", ") + ") ON CONFLICT (kind, ns, name, signature) DO UPDATE SET object_oid=EXCLUDED.object_oid, logical_name=EXCLUDED.logical_name, dependencies=EXCLUDED.dependencies, digest=EXCLUDED.digest;"
	return DDLStep{SQL: sql, SingleStatement: true}
}

func (g DDLGenerator) guardObject(o registeredObject, extra string) DDLStep {
	body := "BEGIN\n  IF NOT EXISTS (SELECT 1 FROM " + g.registryName() + " WHERE " + o.filter() + " AND object_oid=" + o.oid + extra + ") THEN\n    RAISE EXCEPTION 'gcorm ownership or object attributes changed';\n  END IF;\nEND;"
	return DDLStep{SQL: "DO " + dollarQuoted(body) + ";", SingleStatement: true}
}

func (g DDLGenerator) forgetObject(o registeredObject) DDLStep {
	return DDLStep{SQL: "DELETE FROM " + g.registryName() + " WHERE " + o.filter() + ";", SingleStatement: true}
}

func (g DDLGenerator) functionObject(f *ir.Function) registeredObject {
	reg := g.qualifiedName(f.Schema, f.DBName) + "(" + f.InputTypes() + ")"
	oid := "pg_catalog.to_regprocedure(" + quoteSQLString(reg) + ")::oid"
	data, _ := json.Marshal([]any{f.Parameters, f.Returns, f.Language, strings.TrimSpace(f.Body)})
	return registeredObject{kind: "function", ns: f.Schema, name: f.DBName, signature: f.InputTypes(), oid: oid, logicalName: f.Name, deps: f.DependsOn, digest: fmt.Sprintf("%x", sha256.Sum256(data))}
}

// AdoptionSteps records a live, equivalent function after explicit approval.
// Bind to the observed OID so a concurrently recreated function is not adopted.
func (g DDLGenerator) AdoptionSteps(f *ir.Function, oid int64) []DDLStep {
	obj := g.functionObject(f)
	obj.oid = fmt.Sprintf("(SELECT oid FROM pg_catalog.pg_proc WHERE oid=%d AND oid=%s)", oid, obj.oid)
	return []DDLStep{g.registryDDL(), g.recordObject(obj)}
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
		guard := ` AND EXISTS (SELECT 1 FROM pg_catalog.pg_proc p WHERE p.oid=object_oid
        AND NOT p.prosecdef AND p.proconfig IS NULL AND NOT p.proleakproof
        AND NOT p.proisstrict AND p.provolatile='v' AND p.proparallel='u'
        AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid='pg_catalog.pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e'))`
		steps = append(steps, g.guardObject(o, guard))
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
		sql := verb + g.qualifiedName(f.Schema, f.DBName) + "(" + strings.Join(params, ", ") + ") RETURNS " + f.Returns + " LANGUAGE " + f.Language + " SECURITY INVOKER AS " + dollarQuoted(f.Body) + ";"
		steps = append(steps, DDLStep{SQL: sql, SingleStatement: true})
	}
	return append(steps, g.recordObject(g.functionObject(f)))
}
