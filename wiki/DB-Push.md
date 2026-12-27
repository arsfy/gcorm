# DB Push

`gco db push` introspects a live PostgreSQL, MySQL, or SQLite database, diffs
it against your `.gcorm` schema, and applies the required DDL. For CLI-free Go
deployments using `embed.FS`, see [Embedded DB Push](Embedded-DB-Push.md).
For when to prefer versioned SQL migrations, see [Home](Home.md#choosing-db-push-vs-migrations).

## Usage & Connection Resolution

```sh
gco db push --schema schema --dry-run
gco db push --schema schema
gco db push --schema schema --url "$DATABASE_URL"
gco db push --config gco.config.yaml
```

Database URL precedence:
1. `--url <connection-url>`
2. `datasource url = env("NAME")`
3. `datasource url = "literal-url"`

Unknown flags, missing values, and duplicate scalar flags fail before connecting.

## Execution Lifecycle

1. Compile `.gcorm` files and referenced `sqlFile()` sources.
2. Introspect the live database and compute the diff.
3. Refuse destructive or review-required changes unless `--force` is set.
4. Execute DDL (transactional on PostgreSQL and SQLite; per-statement on MySQL).
5. Persist ownership changes, run planned PostgreSQL seeds, and record the
   schema hash in `__gco_schema_pushes`.

The CLI reports structural changes, external index handoffs, approved adoptions,
and seed executions separately. PostgreSQL `Idempotent` seeds run on every real
push even when there are zero structural changes.

## Preview (`--dry-run`)

```sh
gco db push --schema schema --dry-run
gco db push --schema schema --dry-run --force
```

`--dry-run` inspects the live catalog and prints structural SQL, ownership
handoffs, and seed metadata (`ID`, `Mode`, `Checksum`) without writing to the
database, creating metadata tables, or running seed DML.

Because the same safety check runs during preview, keep `--dry-run` when adding
`--force` to inspect risky SQL before applying. On PostgreSQL, comparing
`CHECK` constraints and partial/expression indexes may create rolled-back
temporary tables inside savepoints, which requires `TEMP` privileges.

## Destructive & Review-Required Changes

By default, `db push` refuses risky operations—including table/column drops,
new unique constraints or unique indexes on existing tables, index rebuilds,
`CHECK` or identity-mode changes, function drops, and trigger replacements—and
lists every affected object. Pass `--force` only after reviewing the dry-run
plan and taking a backup.

## External index ownership

PostgreSQL identifies an external index by `(schema, table, physical_name)`.
Declare `@@unmanagedIndex("by_total")` on the model to delegate ownership:

| Transition | Behavior |
| --- | --- |
| Existing index -> `@@unmanagedIndex` | Preserves index and OID; ignores definition drift |
| Missing index -> `@@unmanagedIndex` | Warns; does not create the index |
| Managed -> `@@unmanagedIndex` | Records handoff in `__gco_unmanaged_indexes` without dropping |
| `@@unmanagedIndex` -> equivalent managed | Resumes management with zero index DDL |
| `@@unmanagedIndex` -> different managed | Plans rebuild under review/approval |
| Remove `@@unmanagedIndex` with no replacement | Live index planned for drop (requires `--force`) |

**Protection rules:**
- An index cannot be both managed and unmanaged at once.
- Primary keys and unique constraints cannot use `@@unmanagedIndex`.
- Dropping a table or column that destroys a protected index is **blocked even
  with `--force`** until protection is explicitly released.
- **Unrepresentable native keys:** PostgreSQL primary/unique constraints with
  `DEFERRABLE`, `NULLS NOT DISTINCT`, or `INCLUDE` columns emit a warning.
  Unrelated changes proceed, but dropping or replacing the key, its columns, or
  its table is blocked even with `--force`. `gco introspect` refuses lossy
  exports for these keys (Go exporters return only `// ERROR` comments).
- Treat missing external-index warnings as deployment prerequisites—GCORM
  cannot guarantee uniqueness for an index owned by another tool.

## Adopting an existing PostgreSQL project

1. **Upgrade together:** ship the updated CLI, runtime, generated client, and
   all referenced `.sql` files in one release. Ensure only one manager writes
   each database object during cutover.
2. **Test on an isolated restore:** verify default namespace, `schemas`, and
   existing constraints/indexes/functions/triggers. Add `@@unmanagedIndex(...)`
   for DBA-managed standalone indexes.
3. **Dry-run and approve matching objects explicitly:** `--force` never
   authorizes adoption. Pass logical names with repeatable flags:

   ```sh
   gco db push --schema schema --dry-run \
     --adopt-function AuditChange \
     --adopt-trigger SourceA.audit_a
   ```

4. **Apply and verify:** inspect signatures, bodies (internal whitespace is
   preserved), grants, and planned seeds. Run without `--dry-run`, verify row
   counts, OIDs, and grants, then confirm a second `--dry-run` reports zero
   structural changes.
5. **Retire legacy DDL scripts** only after cutover is verified.

Adoption requires matching signatures, bodies, volatility, NULL handling, and
parallel safety. Overloads with different input types are distinct objects;
extension members and functions with `SECURITY DEFINER`, non-default `COST`,
or custom `SET` remain external.

If a registered function has drifted from its recorded definition and Push
would alter its strictness or parallel safety, Push requires review—inspect
`--dry-run --force` and reconcile manual edits before applying. Changing a
function's body, volatility, or strictness may also scan existing rows to
[revalidate affected managed checks](Migrations.md#postgresql-objects-and-ordering).

### Reverse export

```sh
gco introspect --url "$DATABASE_URL" --schema schema --output review
gco validate --schema review
gco db push --schema review --dry-run
```

- Always write to a fresh output directory.
- Passing `--schema` preserves prior logical names, `@@unmanagedIndex`
  declarations, unchanged `sqlFile()` references (copying used `.sql` files and
  refusing to overwrite modified content), and `seed` blocks.
- Without `--schema`, a bare catalog cannot infer seeds, and standalone
  representable indexes export as managed.
- PostgreSQL indexes with unrepresentable options (e.g., `INCLUDE`, or unique
  indexes with custom sort/collation/opclass) export with a warning and
  `@@unmanagedIndex` so Push leaves them untouched.
- Functions emit `volatility = Immutable` or `volatility = Stable` and omit
  the default `Volatile`.

## Provider Notes

### PostgreSQL
- **Default schema & `search_path`:** resolves from `datasource.schema`, a
  single `datasource.schemas` entry, the first non-`$user` URL `search_path`
  entry, or `public`. Real pushes create the default schema if missing and set
  `search_path` to `<default>, public`.
- **Multi-schema scope:** introspects every entry in `datasource.schemas` and
  every model `@@schema` (plus the default schema unless `schemas` omits it and
  every model declares `@@schema`). Enum types live in the default schema.
- **Enum additions:** `ALTER TYPE ... ADD VALUE` commits in a separate locked
  transaction first, then the remaining changes replan and run in the final
  transaction (with seeds last). If the final transaction fails, committed enum
  values remain.
- **Catalog matching:** partitions of partitioned tables are ignored; generated
  (`STORED`) columns and `dbgenerated()` defaults are preserved; legacy
  `@default(autoincrement())` matches both `ALWAYS` and `BY DEFAULT`; plain
  unique indexes match `@@unique`/`@unique`; explicit index names must fit
  within 63 bytes (legacy truncated generated names are still matched).
- **Expression probes:** when either side of a `dbgenerated()` default calls
  a managed function, Push compares the expression and can update an existing
  default—skipping DDL when the only difference is a schema prefix on an
  unambiguously visible function, and otherwise batching default probes per
  target table in a temporary table inside a rolled-back savepoint (splitting
  failed batches to isolate new functions). On read-only connections, uncertain
  default differences remain in the plan for rechecking on a writable
  connection, while check and partial/expression index probes still require
  temporary tables and fail on read-only or insufficient-privilege connections.

### MySQL
- Include `parseTime=true` in DSNs when using `DateTime` fields.
- DDL commits statement-by-statement; a failed push can leave earlier
  statements applied.

### SQLite
- Supports file paths and `file:`/`sqlite://` URLs.
- Named partial unique indexes on columns survive introspection and table
  rebuilds (see [Conditional uniqueness](Schema-Guide.md#conditional-uniqueness)).
- Table rebuilds preserve child rows, `AUTOINCREMENT` counters, and native
  triggers; foreign keys, views, and managed triggers are verified before commit.
