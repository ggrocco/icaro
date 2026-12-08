#!/usr/bin/env bash
# Mutation-tests only the Go code changed since BASE (a branch or commit; CI passes the pull
# request's base branch) and fails when fewer than THRESHOLD percent of the mutants the tests
# reached are killed. Gremlins' own --threshold-efficacy scores a diff that reaches no mutant
# (no Go code changed, or only lines with nothing to mutate) as 0% and fails it, so the score
# is checked here from its JSON report instead, and such a diff passes. Needs jq.
set -euo pipefail

BASE=${1:?usage: $0 BASE THRESHOLD}
THRESHOLD=${2:?usage: $0 BASE THRESHOLD}
GREMLINS=${GREMLINS:?set GREMLINS to the gremlins command, as the Makefile does}
cd "$(git rev-parse --show-toplevel)"

report=$(mktemp)
trap 'rm -f "$report"' EXIT

# GREMLINS is a command line ("go run ...@version"), so it is split into words on purpose.
# shellcheck disable=SC2086
$GREMLINS unleash --diff "$BASE" --output "$report" .

if [ ! -s "$report" ]; then
  echo "no changed Go code to mutate since $BASE"
  exit 0
fi

killed=$(jq -r '.mutants_killed // 0' "$report")
lived=$(jq -r '.mutants_lived // 0' "$report")
if [ $((killed + lived)) -eq 0 ]; then
  echo "no test reached a mutant in the Go code changed since $BASE: nothing to score"
  exit 0
fi

efficacy=$(jq -r '.test_efficacy' "$report")
if awk -v e="$efficacy" -v t="$THRESHOLD" 'BEGIN { exit !(e < t) }'; then
  echo "test efficacy ${efficacy}% is below ${THRESHOLD}%: $lived of $((killed + lived)) changed-code mutants lived"
  exit 1
fi
echo "test efficacy ${efficacy}% meets ${THRESHOLD}%"
