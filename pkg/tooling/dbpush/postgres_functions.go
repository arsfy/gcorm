package dbpush

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

type objectKey struct{ kind, ns, name, signature string }
type objectRecord struct {
	oid          int64
	digest       string
	logical      string
	dependencies []string
}

func (c *postgresCatalog) loadObjects(ctx context.Context, db sqlRunner) error {
	if !c.hasObjectRegistry {
		return nil
	}
	rows, err := db.QueryContext(ctx, "SELECT kind,ns,name,signature,object_oid::bigint,logical_name,dependencies,digest FROM "+quotePostgresIdent(c.defaultSchema)+"."+migrate.ObjectRegistry+" ORDER BY kind,ns,name,signature")
	if err != nil {
		return fmt.Errorf("read object registry: %w", err)
	}
	defer rows.Close()
	c.objects = map[objectKey]objectRecord{}
	for rows.Next() {
		var k objectKey
		var rec objectRecord
		var deps []byte
		if err := rows.Scan(&k.kind, &k.ns, &k.name, &k.signature, &rec.oid, &rec.logical, &deps, &rec.digest); err != nil {
			return err
		}
		if err := json.Unmarshal(deps, &rec.dependencies); err != nil {
			return fmt.Errorf("invalid object registry dependencies: %w", err)
		}
		c.objects[k] = rec
	}
	return rows.Err()
}

// Read only declared and previously registered names. A schema referenced
// solely by a function must never extend the scope of table management.
func loadPostgresFunctions(ctx context.Context, db sqlRunner, c *postgresCatalog, live, target *ir.Schema) error {
	if err := c.loadObjects(ctx, db); err != nil {
		return err
	}
	var schemas, names []string
	seenSchemas := map[string]struct{}{}
	seenNames := map[string]struct{}{}
	addTarget := func(ns, name string) {
		if _, ok := seenSchemas[ns]; !ok {
			seenSchemas[ns] = struct{}{}
			schemas = append(schemas, ns)
		}
		if _, ok := seenNames[name]; !ok {
			seenNames[name] = struct{}{}
			names = append(names, name)
		}
	}
	wanted := map[string]*ir.Function{}
	if target != nil {
		for _, f := range target.Functions {
			addTarget(f.Schema, f.DBName)
			wanted[f.Key()] = f
		}
	}
	for k := range c.objects {
		if k.kind == "function" {
			addTarget(k.ns, k.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT n.nspname,p.proname,p.oid::bigint,l.lanname,pg_catalog.format_type(p.prorettype,NULL),p.prosrc,p.provolatile::text,p.proisstrict,p.proparallel::text,
 pg_catalog.current_setting('transaction_read_only')::boolean,
 pg_catalog.pg_function_is_visible(p.oid) AND NOT EXISTS (
   SELECT 1 FROM pg_catalog.pg_proc other WHERE other.proname=p.proname
   AND other.pronamespace<>p.pronamespace AND pg_catalog.pg_function_is_visible(other.oid)
 ), pg_catalog.quote_ident(n.nspname),pg_catalog.quote_ident(p.proname),
 COALESCE((SELECT json_agg(json_build_object('Name',coalesce(p.proargnames[a.i],''),'Type',pg_catalog.format_type(a.t,NULL)) ORDER BY a.i)
           FROM unnest(p.proargtypes::oid[]) WITH ORDINALITY a(t,i)), '[]')::text,
 `+pgsql.FunctionIssue+`,
 EXISTS(SELECT 1 FROM pg_catalog.pg_depend d WHERE d.refclassid='pg_catalog.pg_proc'::regclass AND d.refobjid=p.oid AND d.classid<>'pg_catalog.pg_trigger'::regclass),
 ARRAY(SELECT t.oid::text FROM pg_catalog.pg_trigger t WHERE t.tgfoid=p.oid AND NOT t.tgisinternal AND t.tgparentid=0)::text
FROM pg_catalog.pg_proc p
JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
JOIN pg_catalog.pg_language l ON l.oid=p.prolang
WHERE n.nspname=ANY($1::text[]) AND p.proname=ANY($2::text[])
ORDER BY n.nspname,p.proname,p.oid`, postgresTextArray(schemas), postgresTextArray(names))
	if err != nil {
		return fmt.Errorf("load PostgreSQL functions: %w", err)
	}
	defer rows.Close()
	registeredTriggers := map[string]bool{}
	for k, rec := range c.objects {
		if k.kind == "trigger" {
			registeredTriggers[fmt.Sprint(rec.oid)] = true
		}
	}
	for rows.Next() {
		f := new(ir.Function)
		var params []byte
		var triggers, volatility, parallel, namespace, name string
		var unambiguous bool
		if err := rows.Scan(&f.Schema, &f.DBName, &f.OID, &f.Language, &f.Returns, &f.Body, &volatility, &f.Strict, &parallel, &c.readOnly, &unambiguous, &namespace, &name, &params, &f.Unsupported, &f.ExternalDependents, &triggers); err != nil {
			return err
		}
		switch parallel {
		case "s":
			f.Parallel = "Safe"
		case "r":
			f.Parallel = "Restricted"
		case "u":
			f.Parallel = "Unsafe"
		default:
			return fmt.Errorf("unknown PostgreSQL function parallel safety %q", parallel)
		}
		switch volatility {
		case "i":
			f.Volatility = "Immutable"
		case "s":
			f.Volatility = "Stable"
		case "v":
			f.Volatility = "Volatile"
		default:
			return fmt.Errorf("unknown PostgreSQL function volatility %q", volatility)
		}
		if err := json.Unmarshal(params, &f.Parameters); err != nil {
			return err
		}
		for _, oid := range parsePostgresTextArray(triggers) {
			if !registeredTriggers[oid] {
				f.ExternalDependents = true
			}
		}
		f.Returns = pgsql.ReturnType(f.Returns)
		if f.Returns == "" && f.Unsupported == "" {
			f.Unsupported = "unsupported return type"
		}
		for i := range f.Parameters {
			p := &f.Parameters[i]
			if t := pgsql.ScalarType(p.Type); t != "" {
				p.Type = t
			} else if f.Unsupported == "" {
				f.Unsupported = "unsupported input type"
			}
			if p.Name == "" && f.Unsupported == "" {
				f.Unsupported = "unnamed function parameter"
			}
		}
		key := objectKey{"function", f.Schema, f.DBName, f.InputTypes()}
		rec, registered := c.objects[key]
		if registered && rec.oid == f.OID {
			f.RegisteredDigest = rec.digest
			f.Name = rec.logical
			f.DependsOn = rec.dependencies
		} else {
			decl := wanted[f.Key()]
			if decl == nil {
				continue
			}
			f.Name = decl.Name
			f.External = true
		}
		if unambiguous && !f.External && f.Unsupported == "" {
			if c.visibleFunctions == nil {
				c.visibleFunctions = map[string]string{}
			}
			c.visibleFunctions[name] = namespace
		}
		live.Functions = append(live.Functions, f)
	}
	return rows.Err()
}

type adoption struct {
	name  string
	steps []migrate.DDLStep
}

func planAdoptions(before, target *ir.Schema, names, triggers []string) ([]adoption, error) {
	if len(names)+len(triggers) == 0 {
		return nil, nil
	}
	gen := migrate.DDLGenerator{Dialect: "postgresql", RegistrySchema: before.Datasource.Schema}
	var out []adoption
	for _, name := range names {
		var decl *ir.Function
		for _, f := range target.Functions {
			if f.Name == name {
				decl = f
				break
			}
		}
		if decl == nil {
			return nil, fmt.Errorf("unknown function for adoption %q", name)
		}
		i := slices.IndexFunc(before.Functions, func(f *ir.Function) bool { return f.Key() == decl.Key() })
		if i < 0 {
			return nil, fmt.Errorf("function %s is missing; cannot adopt it", name)
		}
		f := before.Functions[i]
		if !f.External {
			continue
		}
		if f.Unsupported != "" || !migrate.SameFunctionDefinition(f, decl) {
			return nil, fmt.Errorf("cannot adopt %s: definitions must match and use supported attributes %s", name, f.Unsupported)
		}
		f.External = false
		f.DependsOn = decl.DependsOn
		out = append(out, adoption{name: decl.Name, steps: gen.AdoptionSteps(decl, f.OID)})
	}
	for _, name := range triggers {
		m, tr, actual := findTriggerPair(before, target, name)
		if actual == nil {
			return nil, fmt.Errorf("missing shared trigger for adoption %q (expected Model.trigger)", name)
		}
		if !actual.External {
			continue
		}
		if !migrate.TriggerDefinitionsEqual(m, actual, tr) {
			return nil, fmt.Errorf("cannot adopt trigger %s: definitions must match", name)
		}
		actual.External = false
		out = append(out, adoption{name: name, steps: gen.TriggerAdoptionSteps(m, tr, actual.OID)})
	}
	return out, nil
}

func findTriggerPair(before, target *ir.Schema, name string) (*ir.Model, *ir.Trigger, *ir.Trigger) {
	model, trigger, _ := strings.Cut(name, ".")
	for _, m := range target.Models {
		if m.Name != model {
			continue
		}
		ns := m.Schema
		if ns == "" {
			ns = before.Datasource.Schema
		}
		live := findPostgresTargetModel(before, before.Datasource.Schema, ns, m.TableName())
		if live == nil {
			break
		}
		find := func(m *ir.Model) *ir.Trigger {
			for _, tr := range m.Triggers {
				if tr.Name == trigger && tr.Function != "" {
					return tr
				}
			}
			return nil
		}
		if tr := find(m); tr != nil {
			return m, tr, find(live)
		}
	}
	return nil, nil, nil
}

func applyAdoptions(ctx context.Context, tx *sql.Tx, adoptions []adoption) error {
	for _, a := range adoptions {
		for _, step := range a.steps {
			if _, err := tx.ExecContext(ctx, strings.TrimSuffix(step.SQL, ";")); err != nil {
				return fmt.Errorf("adopt %s: %w", a.name, err)
			}
		}
	}
	return nil
}
