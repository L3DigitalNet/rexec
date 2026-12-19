#!/usr/bin/env bash
set -euo pipefail

# Keep editor scratch and nested worktrees out of checks, even on a developer machine.
git ls-files --stage -z -- '*.md' '*.json' '*.jsonc' '*.yml' '*.yaml' |
  sed -zn '/^100[0-9]* /s/^[^\t]*\t//p' |
  xargs -0 -r npx --yes prettier@3.9.6 --check --

git ls-files -z -- '*.md' ':!.pytest_cache/**' ':!.ruff_cache/**' ':!.venv/**' ':!node_modules/**' |
  sed -z 's/^/:/' |
  xargs -0 -r npx --yes markdownlint-cli2@0.23.2 --no-globs

# Requirements and maintenance notes refer to these IDs across releases.
for file in docs/specs/*.md; do
  grep -Eq '^spec_id: SPEC-[A-Z0-9]+$' "$file" || { echo "Missing spec_id in $file" >&2; exit 1; }
done
awk '/^spec_id: / && seen[$2]++ { print "Duplicate spec_id " $2 " in " FILENAME; exit 1 }' docs/specs/*.md
