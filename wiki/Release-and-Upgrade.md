# Release and Upgrade

## Upgrading from v0.2.9

1. **Upgrade CLI, runtime, and generated clients together** before using new
   PostgreSQL declarations (`@@unique(where:)`, `@@unmanagedIndex`, `@@check`,
   `@identity`, `function`, `seed`, `sqlFile()`). Update `//go:embed` patterns
   to include `.sql` files and rebuild migrator binaries. Older binaries cannot
   manage the new tracking tables safely.
2. **Validate existing schemas:** run `gco validate`. Replace any previously
   ignored `@@index(..., unique: true)` with a named `@@unique(..., where: ...)`
   after checking live data for duplicates. Legacy `@default(autoincrement())`
   remains compatible with both PostgreSQL identity modes.
3. **Adopt live databases safely:** follow
   [Adopting an existing PostgreSQL project](DB-Push.md#adopting-an-existing-postgresql-project)
   on a restored backup before retiring legacy startup DDL scripts.

## CLI Version & Upgrades

Check the installed CLI version:

```sh
gco version
```

Upgrade a binary installed via `go install`:

```sh
gco upgrade
```

- `gco upgrade` resolves the latest GitHub release tag and runs
  `go install github.com/arsfy/gcorm/cmd/gco@vX.Y.Z`.
- Normal commands never perform background update checks.
- **Release archives:** manual binary installs are not updated by `gco upgrade`;
  download the new archive from GitHub Releases and replace `gco` on `PATH`.

## Building From Source

```sh
go build ./cmd/gco
go build -ldflags "-X main.Version=v0.3.0" ./cmd/gco
```

Binaries installed with `go install` pick up version metadata from Go build info
automatically.
