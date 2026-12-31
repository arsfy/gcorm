#!/usr/bin/env bash
# Run from the repository root.
set -euo pipefail

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/gco" ./cmd/gco
# The generator resolves imports relative to the output module.
printf 'module example.com/gofmt\n' > "$tmp/go.mod"

for schema in examples/*/schema.gcorm testdata/*.gcorm testdata/multischema/schema pkg/codegen/golang/testdata/workload.gcorm; do
  out="$tmp/generated/$schema"
  echo "Generating $schema"
  "$tmp/gco" generate --schema "$schema" --output "$out"
  if [[ ! -s "$out/client/client.go" ]]; then
    echo "Missing generated client for $schema" >&2
    exit 1
  fi
done

if ! gofmt -d "$tmp/generated" > "$tmp/gofmt.diff" || [[ -s "$tmp/gofmt.diff" ]]; then
  echo "Generated Go files failed the gofmt check" >&2
  cat "$tmp/gofmt.diff"
  exit 1
fi
