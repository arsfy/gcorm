# Database Triggers

Declare row-level triggers with `@@trigger` on the model whose table fires
them.

| Feature | PostgreSQL | SQLite | MySQL |
| --- | --- | --- | --- |
| `Before` / `After` + single `event` (`Insert`, `Update`, `Delete`) + inline `body` | Yes | Yes | Yes |
| `columns` (`UPDATE OF ...`) | Yes | Yes | Rejected |
| `events: [...]`, shared `function`, `args`, `body: sqlFile(...)` | Yes | Rejected | Rejected |

## Inline Triggers

### SQLite and MySQL

```gcorm
model Order {
  id Int @id

  @@map("orders")
  @@trigger(
    name: "audit_order_insert",
    timing: After,
    event: Insert,
    body: "INSERT INTO order_audit (order_id) VALUES (NEW.id);"
  )
}
```

GCORM wraps `body` in a compound `BEGIN ... END` block. End each SQL statement
with `;` and escape newlines (`\n`), quotes (`\"`), and backslashes (`\\`).

### PostgreSQL

Supply a complete PL/pgSQL block (or `body: sqlFile("functions/order.sql")`):

```gcorm
@@trigger(
  name: "audit_order_insert",
  timing: After,
  event: Insert,
  body: "BEGIN\n  INSERT INTO order_audit (order_id) VALUES (NEW.id);\n  RETURN NEW;\nEND;"
)
```

- Return `NEW` from `Before` insert/update and `OLD` from `Before` delete
  (`After` ignores return values). See
  [PostgreSQL trigger functions](https://www.postgresql.org/docs/current/plpgsql-trigger.html).
- GCORM creates a private helper function (`__gco_trg_…`) in the table's schema
  capturing the session's `search_path`. Qualify cross-schema references.
  Moving a table with `@@schema` moves its private helper automatically.
- If an inline trigger was dropped manually, GCORM reuses an unchanged,
  unreferenced private helper; conflicting helpers or custom attributes require
  manual review.

## Shared PostgreSQL functions

Share one `RETURNS trigger` function across multiple tables and pass per-table
string arguments through `TG_ARGV`:

```gcorm
model Audit {
  id       BigInt @id @identity(Always)
  source   String
  sourceId BigInt @map("source_id")
  op       String

  @@map("audit")
  @@schema("inbox")
}

function InboxSourceChange {
  schema     = "inbox"
  name       = "source_change"
  parameters = []
  returns    = "trigger"
  language   = "plpgsql"
  body       = sqlFile("functions/source_change.sql")
  dependsOn  = [Audit]
}

model Comment {
  cid     BigInt @id
  content String @map("body")
  likes   Int    @default(0)

  @@map("comment")
  @@trigger(
    name: "inbox_comment",
    timing: After,
    events: [Insert, Delete, Update],
    columns: [content],
    function: InboxSourceChange,
    args: ["cid"]
  )
}
```

```sql
-- functions/source_change.sql
DECLARE
  row_data jsonb;
BEGIN
  IF TG_OP = 'DELETE' THEN
    row_data := to_jsonb(OLD);
  ELSE
    row_data := to_jsonb(NEW);
  END IF;
  INSERT INTO inbox.audit(source, source_id, op)
  VALUES (TG_TABLE_NAME, (row_data ->> TG_ARGV[0])::bigint, TG_OP);
  RETURN NULL;
END;
```

**Rules:**
- Specify exactly one of `event` or `events` (non-empty, no duplicates; order
  does not affect diffing).
- Specify exactly one of `body` or `function`. Only `function` accepts `args`
  (string literals; order, empty strings, quotes, and backslashes are preserved).
- Updating the shared function body alone does **not** recreate trigger bindings.
- Removing a trigger binding—even the last one—leaves the declared shared
  function in place.
- Adopt existing native functions and bindings explicitly via
  [PostgreSQL adoption](DB-Push.md#adopting-an-existing-postgresql-project).

## Limiting Update Triggers (`columns`)

Add `columns: [field1, field2]` to emit `UPDATE OF "col1", "col2"` on
PostgreSQL and SQLite (`@map` names are resolved automatically).

- Requires `event: Update` or `events` containing `Update`; list distinct
  scalar fields on the same model.
- Fires whenever a listed column appears in `UPDATE ... SET`, even if its value
  did not change (compare `OLD` and `NEW` inside the body when needed).
- Column order is ignored during diffing (`[a, b]` equals `[b, a]`).
- On MySQL, `columns` is rejected—compare `OLD` and `NEW` in the trigger body.

## Naming, SQL & Lifecycle

- **Uniqueness:** trigger `name` must be unique per table on PostgreSQL and
  database-wide on MySQL and SQLite.
- **Physical names:** use mapped table and column names inside `body`.
- **Advanced SQL:** use custom SQL migrations for statement-level triggers,
  `WHEN` clauses, constraint triggers, and transition tables.
- **Changes & rollbacks:** updating or removing a managed trigger requires
  `--force` in `db push`. `down.sql` restores previous trigger definitions but
  cannot undo prior trigger side effects.
- **MySQL scripts:** migration files emit `DELIMITER` blocks for the `mysql`
  CLI; `db push` sends each definition as one driver statement. Because MySQL
  commits DDL per statement, a failed replacement can leave the old trigger
  dropped until fixed and re-pushed.
- **External triggers & SQLite rebuilds:** native triggers created outside
  GCORM stay untouched until explicitly adopted. PostgreSQL Push refuses to
  drop a table or `UPDATE OF` column referenced by an external trigger. During
  a SQLite table rebuild, `db push` preserves native triggers and verifies
  managed triggers compile against the rebuilt table (include native triggers
  manually in reviewed SQLite migration files).
