#!/usr/bin/env bash
# Copies the files that belong in the public repo into a new directory,
# with no git history. Ignored files (keys, build output) are left out.
#
# Usage: scripts/export-public.sh <empty target directory>
set -euo pipefail
cd "$(dirname "$0")/.."

dest=${1:?usage: scripts/export-public.sh <empty target directory>}
if [[ -e "$dest" && -n "$(ls -A "$dest")" ]]; then
  echo "$dest is not empty" >&2
  exit 1
fi
mkdir -p "$dest"

git ls-files --cached --others --exclude-standard -z |
  while IFS= read -r -d '' f; do
    [[ -e "$f" ]] || continue # deleted in the working tree
    [[ "$f" == notes/* ]] && continue # internal notes stay private
    [[ "$f" == docs/paper/* ]] && continue # paper returns once rebuilt
    mkdir -p "$dest/$(dirname "$f")"
    cp -p "$f" "$dest/$f"
  done

# Words that must not reach the public tree.
if grep -rniE --exclude=export-public.sh 'gnopulse|gnodexer|79\.143\.|/Users/' "$dest"; then
  echo "found private references above; fix them before publishing" >&2
  exit 1
fi
# The internal review findings stay private (notes/security-review.md).
if grep -rlE --exclude=export-public.sh 'security-review|Pre-deploy review|Internal review \(Oct 2026\)' "$dest"; then
  echo "internal review findings found in the files above; they must stay in notes/" >&2
  exit 1
fi
echo "exported $(find "$dest" -type f | wc -l | tr -d ' ') files to $dest"
