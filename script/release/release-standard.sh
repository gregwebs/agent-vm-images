#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
case "${1:-}" in prepare | publish) ;; *) echo "usage: $0 prepare|publish [named options]" >&2; exit 2 ;; esac
exec /bin/bash "$ROOT/script/release/avm-release.sh" "$@"
