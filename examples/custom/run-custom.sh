#!/usr/bin/env bash
cd "$(dirname "$0")" || exit 1
if [[ "${1:-}" == "__fn-list" ]]; then
  export REQPAD_ENTRYPOINT_ONLY=1
fi
exec go run . "$@"
