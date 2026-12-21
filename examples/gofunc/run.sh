#!/usr/bin/env bash
cd "$(dirname "$0")" || exit 1
if [[ "${1:-}" == "__fn-list" ]]; then
  go run . "$@" | jq '{SLUGIFY, UPPER}'
  exit $?
fi
exec go run . "$@"
