#!/bin/sh
# Native probe dispatch stays separate from host orchestration.
# The names are stated here rather than read from pnpmenv's list: this is the
# in-container body, which runs where no Go caller exists, and the preflight it
# mirrors is the Go consumer's. script/test/standard-node-consumers-self-test.py's
# `fixture runtime-override guard` case reddens when this line goes.
set -eu
[ -z "${NODE_OPTIONS:-}${NODE_PATH:-}${BUN_OPTIONS:-}" ] || {
    echo 'standard-node-consumers: manager runtime overrides are unsupported' >&2
    exit 1
}
exec python3 /source/script/test/fixtures/standard-node-consumers.py "$@"
