#!/bin/sh
# Print the CHANGELOG.md section for a version (with or without a leading v).
# Exits 1 if the version has no section or the section is empty.
#   scripts/changelog-notes.sh v0.1.0
set -eu
v=${1:?usage: changelog-notes.sh VERSION}
v=${v#v}
file=${2:-CHANGELOG.md}
notes=$(awk -v v="$v" '
  /^## \[/ { if (found) exit; if (index($0, "## [" v "]") == 1) { found = 1; next } }
  /^\[[^]]+\]: / { next }          # link reference definitions
  found { print }
' "$file" | sed -e '/./,$!d')       # drop leading blank lines
if [ -z "$(printf '%s' "$notes" | tr -d '[:space:]')" ]; then
  echo "CHANGELOG.md has no entry for $v. Add a '## [$v] - YYYY-MM-DD' section before tagging." >&2
  exit 1
fi
printf '%s\n' "$notes"
