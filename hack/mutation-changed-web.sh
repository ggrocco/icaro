#!/usr/bin/env bash
# Mutation-tests only the web source files changed since BASE (a branch or commit; CI passes the
# pull request's base branch), ADR 0059. Tests and main.tsx are left out, as in
# web/stryker.config.mjs. A changed .tsx component is mutated only when it has its own test file
# beside it (Graph.tsx with Graph.test.tsx), so a pull request touching untested markup isn't
# failed for it; every .ts module is. With no such file changed it says so and exits 0.
set -euo pipefail

BASE=${1:?usage: $0 BASE}
cd "$(git rev-parse --show-toplevel)"

files=()
while IFS= read -r path; do
  case $path in
    *.tsx) [ -f "${path%.tsx}.test.tsx" ] || continue ;;
  esac
  files+=("${path#web/}")
done < <(
  git diff --name-only --diff-filter=AMR "$(git merge-base "$BASE" HEAD)" -- 'web/src/*.ts' 'web/src/*.tsx' |
    grep -vE '\.test\.tsx?$|^web/src/main\.tsx$' || true
)

if [ ${#files[@]} -eq 0 ]; then
  echo "no web source file changed since $BASE: nothing to mutate"
  exit 0
fi

printf 'mutating %d changed file(s):\n' "${#files[@]}"
printf '  %s\n' "${files[@]}"
cd web
npx stryker run --mutate "$(IFS=,; echo "${files[*]}")"
