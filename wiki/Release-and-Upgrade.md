# Release And Upgrade

This page explains how GCORM CLI versions are built, checked, and upgraded.

## Upgrading a v0.2.9 project

Install a CLI and Go module build containing the new syntax before adopting
it. Regenerate the client, update embedded file patterns and rebuild the
migrator. Keep SQL sources and generated migration artifacts together in
review. Older binaries cannot safely manage the new declarations or their
tracking tables.

First validate existing schemas. Replace any ignored `@@index(unique: true)`
with a reviewed `@@unique` declaration and check for existing duplicates.
Legacy `@default(autoincrement())` can stay in place. Test the release
against a restore, declare external indexes, approve matching functions
and trigger bindings explicitly, then verify a second preview. Coordinate
the switchover with any startup DDL scripts. Follow the
[existing project checklist](DB-Push.md#adopting-an-existing-postgresql-project)
before retiring those scripts.

## Version Output

```sh
gco version
```

The command prints the local CLI version. It does not upgrade the binary.

## Upgrade Command

```sh
gco upgrade
```

`gco upgrade` checks the latest available release and upgrades the CLI only when
the current binary was installed with:

```sh
go install github.com/arsfy/gcorm/cmd/gco@version
```

The upgrade path uses the concrete latest GitHub release tag:

```sh
go install github.com/arsfy/gcorm/cmd/gco@va.b.c
```

## Manual Binary Installs

If you installed `gco` from a release archive, update manually:

1. Download the new archive from GitHub Releases.
2. Replace the old `gco` binary.
3. Run `gco version`.

Manual binaries are not replaced by `gco upgrade`.

## Source Builds

For local development:

```sh
go build ./cmd/gco
```

Release builds can inject a version with linker flags:

```sh
go build -ldflags "-X main.Version=v0.1.0" ./cmd/gco
```

When installed through `go install`, Go build metadata can also provide module
version information.

## Update Checks

GCORM does not need to check for updates on every normal command. The intended
update workflow is explicit:

```sh
gco upgrade
```

This keeps normal CLI commands predictable and avoids unexpected network checks
during validation, generation, or database workflows.
