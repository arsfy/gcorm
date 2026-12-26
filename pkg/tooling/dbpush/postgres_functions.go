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
	logical      string
	dependencies []string
}

func (c *postgresCatalog) loadObjects(ctx context.Context, db sqlRunner) error {
	if !c.hasObjectRegistry {
		return nil
	}
	rows, err := db.QueryContext(ctx, "SELECT kind,ns,name,signature,object_oid::bigint,logical_name,dependencies FROM "+quotePostgresIdent(c.defaultSchema)+"."+migrate.ObjectRegistry+" ORDER BY kind,ns,name,signature")
	if err != nil {
		return fmt.Errorf("read object registry: %w", err)
	}
	defer rows.Close()
	c.objects = map[objectKey]objectRecord{}
	for rows.Next() {
		var k objectKey
		var rec objectRecord
		var deps []byte
		if err := rows.Scan(&k.kind, &k.ns, &k.name, &k.signature, &rec.oid, &rec.logical, &deps); err != nil {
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
	wanted := map[string]*ir.Function{}
	if target != nil {
		for _, f := range target.Functions {
			schemas = append(schemas, f.Schema)
			names = append(names, f.DBName)
			wanted[f.Key()] = f
		}
	}
	for k := range c.objects {
		if k.kind == "function" {
			schemas = append(schemas, k.ns)
			names = append(names, k.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT n.nspname,p.proname,p.oid::bigint,l.lanname,pg_catalog.format_type(p.prorettype,NULL),p.prosrc,
 COALESCE((SELECT json_agg(json_build_object('Name',coalesce(p.proargnames[a.i],''),'Type',pg_catalog.format_type(a.t,NULL)) ORDER BY a.i)
           FROM unnest(p.proargtypes::oid[]) WITH ORDINALITY a(t,i)), '[]')::text,
 CASE WHEN EXISTS(SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid='pg_catalog.pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e') THEN 'extension member'
      WHEN p.prosecdef THEN 'SECURITY DEFINER'
      WHEN p.proconfig IS NOT NULL THEN 'custom SET configuration'
      WHEN p.prokind<>'f' OR p.proretset OR p.proargmodes IS NOT NULL OR p.pronargdefaults<>0 OR p.provariadic<>0 THEN 'unsupported function signature'
      WHEN p.provolatile<>'v' OR p.proparallel<>'u' OR p.proisstrict OR p.proleakproof OR p.procost<>100 OR p.prosupport<>0 THEN 'unsupported execution attributes'
      WHEN l.lanname NOT IN ('sql','plpgsql') THEN 'unsupported language'
      ELSE '' END,
 EXISTS(SELECT 1 FROM pg_catalog.pg_depend d WHERE d.refclassid='pg_catalog.pg_proc'::regclass AND d.refobjid=p.oid AND d.classid<>'pg_catalog.pg_trigger'::regclass),
 ARRAY(SELECT t.oid::text FROM pg_catalog.pg_trigger t WHERE t.tgfoid=p.oid AND NOT t.tgisinternal)::text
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
		var triggers string
		if err := rows.Scan(&f.Schema, &f.DBName, &f.OID, &f.Language, &f.Returns, &f.Body, &params, &f.Unsupported, &f.ExternalDependents, &triggers); err != nil {
			return err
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
		if f.Returns == "" {
			f.Unsupported = "unsupported return type"
		}
		for i := range f.Parameters {
			p := &f.Parameters[i]
			if t := pgsql.ScalarType(p.Type); t != "" {
				p.Type = t
			} else {
				f.Unsupported = "unsupported input type"
			}
			if p.Name == "" {
				f.Unsupported = "unnamed function parameter"
			}
		}
		key := objectKey{"function", f.Schema, f.DBName, f.InputTypes()}
		rec, registered := c.objects[key]
		if registered && rec.oid == f.OID {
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
		live.Functions = append(live.Functions, f)
	}
	return rows.Err()
}

type functionAdoption struct {
	fn  *ir.Function
	oid int64
}

func planAdoptions(before, target *ir.Schema, names []string) ([]functionAdoption, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var out []functionAdoption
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
		out = append(out, functionAdoption{decl, f.OID})
	}
	return out, nil
}

func applyAdoptions(ctx context.Context, tx *sql.Tx, schema string, adoptions []functionAdoption) error {
	gen := migrate.DDLGenerator{Dialect: "postgresql", RegistrySchema: schema}
	for _, a := range adoptions {
		for _, step := range gen.AdoptionSteps(a.fn, a.oid) {
			if _, err := tx.ExecContext(ctx, strings.TrimSuffix(step.SQL, ";")); err != nil {
				return fmt.Errorf("adopt function %s: %w", a.fn.Name, err)
			}
		}
	}
	return nil
}
