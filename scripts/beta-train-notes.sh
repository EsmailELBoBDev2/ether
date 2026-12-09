#!/usr/bin/env bash
# Materialize the train's immutable notes for a tag on the verified code commit.
# Manually prepared releases keep reading their checked-in notes.
set -euo pipefail

tag="${1:?release tag required}"
if [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.0-beta\.[1-9][0-9]*$ ]]; then
  ref="refs/tags/$tag"
  marker="$(git for-each-ref --format='%(contents:subject)' "$ref")"
  if [[ "$marker" == "Ether beta train release notes" ]]; then
    notes="$(git for-each-ref --format='%(contents:body)' "$ref")"
    test -n "$notes"
    printf '%s\n' "$notes" > "release-notes/$tag.md"
  fi
fi
