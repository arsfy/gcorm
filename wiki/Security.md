# Security

This page defines GCORM's SQL injection boundary and schema-management trust
model.

## Query Parameterization & LIKE Escaping

All values passed through generated `query.*` helpers (`Equals`, `In`, `Set`,
`Contains`, `StartsWith`, `EndsWith`) are sent as SQL bind parameters—never
concatenated into SQL text.

### LIKE Wildcards Are Escaped

`Contains`, `StartsWith`, and `EndsWith` escape `%`, `_`, and `\` in input
values so untrusted search strings match literally. If your API exposes
wildcard search, parse and validate that grammar in application code rather
than passing raw SQL fragments.

## Raw SQL Is Trusted Code

`client.Raw`, `c.RawRows`, and `c.RawExec` accept trusted SQL text only. Bind
untrusted values as parameters:

```go
// Safe
rows, err := c.RawRows(ctx, "SELECT id FROM users WHERE email = $1", email)

// Unsafe — SQL injection
rows, err := c.RawRows(ctx, "SELECT id FROM users WHERE email = '"+email+"'")
```

Never interpolate untrusted input for table/column names, operators, sort
directions, function names, or `WHERE`/`ORDER BY` fragments. Whitelist
dynamic sorting and filtering against generated helpers:

```go
switch sortParam {
case "created_at":
	q = q.OrderBy(query.User.CreatedAt.Desc())
case "email":
	q = q.OrderBy(query.User.Email.Asc())
default:
	return fmt.Errorf("unsupported sort")
}
```

Validate enum values from user input before casting to `model.<Enum>`.

## Schema, SQL Files & Ownership Trust Model

Treat `.gcorm` files, `sqlFile()` targets, generated migrations, and
`gco introspect` exports as **trusted executable code**:

- **Source confinement:** `sqlFile()` accepts literal relative paths only.
  Disk loaders confine reads to the schema root and reject symlinks in SQL
  paths. Custom `fs.FS` or `compiler.SQLResolver` implementations are part of
  the trusted application and must enforce the same boundary.
- **SQL lexical checks are boundaries, not sandboxes:** lexical checks prevent
  statement splitting and transaction control in seeds/expressions, but DML can
  still invoke functions or fire triggers. Keep seed scripts non-sensitive,
  review all SQL diffs, and avoid secrets in SQL files (migration files and
  `migrate init-sql` embed raw DML, and dry-run previews print function bodies).
- **Least-privilege roles:** separate DDL migrator credentials from application
  runtime credentials. Restrict object creation in the deployment `search_path`
  (including `public`), schema-qualify references inside functions/triggers,
  and review `GRANT`/`EXECUTE` permissions explicitly.
- **Internal metadata protection:** restrict write access to GCORM's metadata
  tables (`__gco_migrations`, `__gco_schema_pushes`, and on PostgreSQL
  `__gco_objects`, `__gco_unmanaged_indexes`, `__gco_seeds`) to the migrator
  role. Tampering with these tables alters ownership and history decisions.
- **Advisory lock & approval boundaries:** PostgreSQL's advisory lock
  serializes cooperating GCORM processes only—coordinate external DDL writers
  separately. `--force` cannot adopt external functions/triggers, release
  `@@unmanagedIndex` protection, or overwrite unsupported objects
  (`SECURITY DEFINER`, extension members, `NOT VALID` checks, unrepresentable
  keys).
- **Credential hygiene:** prefer `env("DATABASE_URL")` over shell-expanded
  `--url` flags (which may appear in process lists) and avoid logging raw DSNs.

## Operational Checklist

- Use least-privilege runtime DB credentials without DDL permissions.
- Enforce upper bounds on user-supplied `Take`/`Skip` pagination arguments.
- Always pass `context.Context` timeouts on database calls.
- Review generated SQL before applying to production.
