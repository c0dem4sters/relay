#!/usr/bin/env bash
# coverage-gate.sh — fail the build unless internal/ statement coverage clears a
# threshold.
#
#   Usage: scripts/coverage-gate.sh <coverage-profile> [threshold-percent]
#     <coverage-profile>  a Go coverage profile: `go test -coverprofile=...`
#     [threshold-percent] minimum required percent (default: 75)
#
# The measure is STATEMENT-weighted (covered statements / total statements), not
# line- or file-weighted, so a fat well-tested file cannot mask a thin untested
# one. Only profile entries under `internal/` count, and generated sqlc code
# (`.../sqlcgen/...`) is excluded from the denominator — it is a build artifact,
# not hand-written source we are on the hook to test.
#
# Fail-closed by construction: a missing/empty profile, or a profile with zero
# matching statements (e.g. the tests never ran), is a FAILURE, not a vacuous
# pass. The pass/fail decision uses the exact ratio, never the rounded display.
set -euo pipefail

profile="${1:?usage: coverage-gate.sh <coverage-profile> [threshold-percent]}"
threshold="${2:-75}"

if [[ ! -s "$profile" ]]; then
  echo "coverage-gate: coverage profile '$profile' is missing or empty" >&2
  exit 1
fi

awk -v threshold="$threshold" '
  # Go profile line: <import-path>/<file>.go:<s>.<c>,<e>.<c> <numStmts> <count>
  NR == 1 && $1 == "mode:" { next }        # skip the "mode: atomic" header
  $1 !~ /\/internal\// { next }            # scope: internal/ packages only
  $1 ~ /\/sqlcgen\//   { next }            # exclude generated sqlc code
  {
    stmts = $(NF - 1)
    count = $NF
    total += stmts
    if (count > 0) covered += stmts
  }
  END {
    if (total == 0) {
      print "coverage-gate: no internal/ statements found in profile " \
            "(did the tests run?) — failing closed" > "/dev/stderr"
      exit 1
    }
    pct = covered * 100 / total
    printf "internal/ statement coverage: %.2f%% (%d/%d statements) — threshold %s%%\n", \
           pct, covered, total, threshold
    # Compare the true ratio, not the printed value; tiny epsilon guards the
    # exact-boundary case (e.g. 75.0000 vs 75) against float noise.
    if (pct + 1e-9 < threshold) {
      print "coverage-gate: FAIL — internal/ coverage is below " threshold "%" > "/dev/stderr"
      exit 1
    }
    print "coverage-gate: PASS"
  }
' "$profile"
