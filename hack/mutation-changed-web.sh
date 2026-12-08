#!/usr/bin/env bash
# Mutation-tests only the web source lines changed since BASE (a branch or commit; CI passes the
# pull request's base branch), ADR 0059, as Gremlins' --diff does for Go. Tests and main.tsx are
# left out, as in web/stryker.config.mjs. A changed .tsx component is mutated only when it has its
# own test file beside it (Graph.tsx with Graph.test.tsx), so a pull request touching untested
# markup isn't failed for it; every .ts module is. Each file is passed with the line ranges its
# diff adds (src/graph.ts:35-37), so lines the pull request did not touch are not scored. With no
# such line changed it says so and exits 0.
set -euo pipefail

BASE=${1:?usage: $0 BASE}
cd "$(git rev-parse --show-toplevel)"
merge_base=$(git merge-base "$BASE" HEAD)

ranges=()
while IFS= read -r path; do
  case $path in
    *.tsx) [ -f "${path%.tsx}.test.tsx" ] || continue ;;
  esac
  # Each hunk header "@@ -a,b +c,d @@" adds lines c..c+d-1 (d defaults to 1; 0 is a deletion).
  while IFS= read -r range; do
    ranges+=("${path#web/}:$range")
  done < <(
    git diff -U0 "$merge_base" -- "$path" |
      sed -nE 's/^@@ -[0-9,]+ \+([0-9]+)(,([0-9]+))? @@.*/\1 \3/p' |
      awk '{ n = ($2 == "") ? 1 : $2; if (n > 0) print $1 "-" $1 + n - 1 }'
  )
done < <(
  git diff --name-only --diff-filter=AMR "$merge_base" -- 'web/src/*.ts' 'web/src/*.tsx' |
    grep -vE '\.test\.tsx?$|^web/src/main\.tsx$' || true
)

if [ ${#ranges[@]} -eq 0 ]; then
  echo "no web source line changed since $BASE: nothing to mutate"
  exit 0
fi

printf 'mutating %d changed line range(s):\n' "${#ranges[@]}"
printf '  %s\n' "${ranges[@]}"
cd web
npx stryker run --mutate "$(IFS=,; echo "${ranges[*]}")"
