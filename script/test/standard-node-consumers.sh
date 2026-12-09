#!/usr/bin/env bash
# The watchdog owns the entire invocation, including setup and cleanup.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# Reject preload injection before any Node subprocess can start.
# The three names are stated here rather than read from pnpmenv's list: this is the
# pre-Node boundary of a host-side audit that owns no Go caller, and the --self-test
# pre-Node guard case reddens when the names leave this line.
[ -z "${NODE_OPTIONS:-}${NODE_PATH:-}${BUN_OPTIONS:-}" ] || {
    echo 'standard-node-consumers: manager runtime overrides are unsupported' >&2
    exit 1
}
if [ "${1:-}" = --self-test ]; then
    [ "$#" -eq 1 ] || exit 2
    exec python3 "$ROOT/script/test/standard-node-consumers-self-test.py"
fi
exec python3 "$ROOT/script/test/host-watchdog.py" 1800 \
    python3 "$ROOT/script/test/standard-node-consumers.py" "$@"
