# Configuration

GCORM works with `.gcorm` files alone, or with an optional YAML config file
(`gco.config.yaml` / `gco.config.yml`).

## Discovery Order

1. Explicit `--config <path>` (not supported by `gco fmt` or `gco introspect`)
2. `gco.config.yaml` or `gco.config.yml` in the current directory
3. Parent directories (up to 5 levels up)
4. `GCO_CONFIG` environment variable
5. Built-in defaults

## Example & Fields

```yaml
schemaRoots:
  - schema
  - modules/billing/schema
migrationDir: migrations
shadowDatabaseURL: ""
generators:
  client: gco-go
format:
  indentWidth: 2
```

| Field | Default | Description |
| --- | --- | --- |
| `schemaRoots` | auto-discovered | Directories or `.gcorm` files (relative to working directory) |
| `migrationDir` | `migrations` | Directory used by `gco migrate` commands |
| `shadowDatabaseURL` | `""` | Reserved for comparison-database workflows |
| `generators` | — | Named generator settings (Go codegen primarily reads the schema `generator` block) |
| `format.indentWidth` | `2` | Indentation width for `gco fmt` |

## Schema Discovery Without Config

When neither `--schema` nor `schemaRoots` is provided, GCORM checks `schema/`,
then `prisma/`, then the current directory. If both `schema/` and `prisma/`
exist, GCORM errors and asks you to pass `--schema` or configure `schemaRoots`.

## Environment Variables

- `GCO_CONFIG`: path to `gco.config.yaml`.
- Datasource variables referenced via `url = env("DATABASE_URL")` in `.gcorm`.
