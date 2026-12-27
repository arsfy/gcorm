# Generated Client

`gco generate` emits three Go packages under your generator `output` directory
(default `./gen`):

- `gen/client`: top-level client, per-model CRUD clients, transactions, raw SQL.
- `gen/query`: type-safe predicates, setters, ordering, and input structs.
- `gen/model`: Go structs and enum constants.

Regenerate all three packages together when upgrading. The model names
`LockPolicy`, `NoWait`, `SkipLocked`, `ExcludedColumn`, and `RawScan` conflict
with generated identifiers. See [locking reads](Querying.md#locking-reads),
[conditional upsert](Querying.md#conditional-upsert), and
[transactional scanning](Querying.md#direct-scanning-inside-a-transaction).

## Setup & Lifetime

Import the matching `database/sql` driver (see [Installation](Installation.md#database-drivers))
and pass `client.WithDialect(...)` (`"postgresql"`, `"mysql"`, or `"sqlite"`):

```go
db, err := sql.Open("pgx", dsn)
if err != nil {
	return err
}
defer db.Close()

c := client.New(db, client.WithDialect("postgresql"))
defer c.Close()
```

PostgreSQL is the default dialect; `client.WithDialect(...)` is required for
MySQL and SQLite. Always close both `c` and `db` explicitly, and pass
request-scoped or timeout `context.Context` values to execution methods.

## Generated Types & Semantics

- **Model structs (`model`):** nullable schema fields (`String?`) become Go
  pointers (`*string`).
- **Enums:** Go constants keep the schema member name and hold the database
  value (`@map` label when set, otherwise the member name).
- **Scalar lists (`String[]`, `Int[]`, enum lists):** generated as Go slices.
  PostgreSQL encodes/scans native 1D array literals; MySQL and SQLite use JSON
  arrays. `NULL` columns scan as `nil`, `NULL` array elements scan as zero
  values, and `nil` slices write as empty lists. `client.Raw[T]` supports the
  same slice scanning.
- **Generated (computed) columns:** read-only—included on structs and usable in
  `Where`/`OrderBy`, excluded from `CreateInput` and `Set`/`SetNull`, and
  rejected on writes.
- **`@@schema`:** on PostgreSQL, models with `@@schema("audit")` emit
  `"audit"."<table>"` in every statement; models without `@@schema` resolve via
  `search_path`. MySQL and SQLite always use bare table names.

### Identity & Partial Uniqueness Guarantees

- **`@identity(Always)`:** readable and filterable, but omitted from normal
  writes and rejected if explicitly assigned (prevents PostgreSQL `428C9`). Use
  `@identity(ByDefault)` when clients must supply explicit IDs.
- **Partial & expression unique indexes:** only `@id`, `@unique`, and
  unconditional `@@unique` generate global unique selectors (`WhereUnique`) and
  `UpsertOne` conflict targets. Because a partial index allows duplicates
  outside its predicate, `UpsertOne` rejects those columns unless an independent
  global unique key also covers them. Use parameterized raw SQL with the
  matching `WHERE` clause (see
  [Conditional uniqueness](Schema-Guide.md#conditional-uniqueness)).

## Transactions & Nested Savepoints

```go
err := c.Tx(ctx, func(tx *client.Client) error {
	if _, err := tx.User.Create().Set(query.User.Email.Set("ada@example.com")).Do(ctx); err != nil {
		return err
	}
	// Nested Tx uses SAVEPOINT / ROLLBACK TO SAVEPOINT / RELEASE SAVEPOINT.
	// On PostgreSQL, the outer transaction stays usable if the inner block fails.
	_ = tx.Tx(ctx, func(inner *client.Client) error {
		_, err := inner.AuditLog.Create().Set(query.AuditLog.Message.Set("created")).Do(ctx)
		return err
	})
	return nil
})
```

## Error Handling

Attach `client.WithErrorHandler` to classify or wrap all database errors
(query, exec, scan, transaction). Validation errors (e.g. unknown fields) do
not pass through the hook. Returning `nil` keeps the original error; returning
a wrapping error preserves `errors.Is`/`errors.As`.

```go
import "github.com/arsfy/gcorm/pkg/runtime/dialect"

c := client.New(db,
	client.WithDialect("postgresql"),
	client.WithErrorHandler(func(err error) error {
		if classified := (dialect.PostgreSQL{}).ClassifyError(err); classified != nil {
			return classified
		}
		return err
	}),
)
```

See [Classifying Database Errors](Troubleshooting.md#classifying-database-errors)
for mapped PostgreSQL SQLSTATE codes.

## Regeneration

After editing `.gcorm` files, re-validate and regenerate:

```sh
gco validate && gco generate
```
