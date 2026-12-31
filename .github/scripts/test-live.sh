#!/usr/bin/env bash
# Run from the repository root with disposable test databases only.
set -euo pipefail

dialect=${1:-}
relations='^TestGeneratedIncludeQueries$'
required=(
  "TestIncludeQueryCount/$dialect"
  "TestPushUniqueRecovery/$dialect"
  "TestPushConcurrentEvolution/$dialect"
  "TestLiveGeneratedClient/$dialect"
  TestMixedLoad TestOtherUniqueKey TestContendedKey TestIndependentInserts
  TestCanceledSavepoint TestFailedBatchSavepoint TestLostSavepoint
  TestBuilderConditional TestBuilderExcluded TestBuilderVersionRace
  TestBuilderRawScan TestBuilderLocks TestBuilderAggregateProjection
  TestBuilderExecAndCounts TestBuilderExecContendedKey
)

case "$dialect" in
  postgresql)
    : "${GCO_TEST_POSTGRES_URL:?Set the disposable PostgreSQL URL}"
    required+=(TestPostgresBigIntIn TestPostgresTextArray 'TestPostgresTextArray/VARCHAR(64)'
      TestPostgresTextArray/UUID 'TestPostgresTextArray/CHAR(36)' TestBuilderClaim/8/32)
    ;;
  mysql)
    : "${GCO_TEST_MYSQL_DSN:?Set the disposable MySQL DSN}"
    required+=(TestBuilderMySQLUpsertCurrentRead TestBuilderClaim/8/32)
    ;;
  sqlite)
    required+=(TestSQLiteIntegerBatch TestTextKeys TestSQLiteKeyPacking)
    ;;
  *)
    echo "Usage: bash $0 {postgresql|mysql|sqlite}" >&2
    exit 2
    ;;
esac

# The split client exercises PostgreSQL arrays and SQLite key packing.
if [[ "$dialect" == postgresql ]]; then
  relations='^(TestGeneratedIncludeQueries|TestSplitRelationsOnly|TestGeneratedClientWorkload)$'
elif [[ "$dialect" == sqlite ]]; then
  relations='^(TestGeneratedIncludeQueries|TestSplitRelationsOnly)$'
fi
if [[ "$dialect" != postgresql ]]; then
  unset GCO_TEST_POSTGRES_URL
fi
if [[ "$dialect" != mysql ]]; then
  unset GCO_TEST_MYSQL_DSN
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT
GCO_TEST_GENERATED_RACE=1 go test -race -v -count=1 ./pkg/codegen/golang \
  -run "$relations" | tee "$log"
GOFLAGS=-race GCO_RUN_LIVE=1 go test -v -count=1 ./pkg/tooling/dbpush \
  -run "^(TestPushUniqueRecovery|TestPushConcurrentEvolution|TestLiveGeneratedClient)$/^${dialect}$" \
  | tee -a "$log"

# Go can report PASS for a parent with skipped or missing children. Other
# dialects may skip, but each required result must come from a running test.
for test in "${required[@]}"; do
  if ! grep -Fq -- "--- PASS: $test (" "$log"; then
    echo "Missing or skipped $dialect test: $test" >&2
    exit 1
  fi
done
