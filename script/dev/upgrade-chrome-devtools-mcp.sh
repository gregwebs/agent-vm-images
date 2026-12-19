#!/usr/bin/env bash
# Maintainer-host maintenance for the Chrome example's pinned MCP selection (#41).
# The policy lives in `avm-pin chrome-mcp-upgrade`; this locator resolves the
# checkout it stands in and execs it.
set -euo pipefail
here=$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
writer=$(bash "$root/script/build/avm-pin.sh") || exit 1
exec "$writer" chrome-mcp-upgrade --root "$root" "$@"
