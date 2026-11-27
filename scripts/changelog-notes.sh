#!/bin/sh
# CHANGELOG.md helper used by the release workflow.
#   scripts/changelog-notes.sh v0.1.0     print that version's section (v optional)
#   scripts/changelog-notes.sh --latest   print the newest released version, e.g. 0.1.0
# Exits 1 if the version has no section, the section is empty, or (with --latest)
# there is no released version yet.
set -eu
file=${2:-CHANGELOG.md}
v=${1:?usage: changelog-notes.sh VERSION|--latest [FILE]}

if [ "$v" = --latest ]; then
  latest=$(sed -n 's/^## \[\([0-9][^]]*\)\].*/\1/p' "$file" | head -n 1)
  [ -n "$latest" ] || { echo "CHANGELOG.md has no released version yet" >&2; exit 1; }
  printf '%s\n' "$latest"
  exit 0
fi

v=${v#v}
notes=$(awk -v v="$v" '
  /^## \[/ { if (found) exit; if (index($0, "## [" v "]") == 1) { found = 1; next } }
  /^\[[^]]+\]: / { next }          # link reference definitions
  found { print }
' "$file" | sed -e '/./,$!d')       # drop leading blank lines
if [ -z "$(printf '%s' "$notes" | tr -d '[:space:]')" ]; then
  echo "CHANGELOG.md has no entry for $v. Add a '## [$v] - YYYY-MM-DD' section before releasing." >&2
  exit 1
fi
printf '%s\n' "$notes"
