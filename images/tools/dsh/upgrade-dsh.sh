#!/usr/bin/env bash
# The dsh upgrade entry point: locate the one writer, then hand the run to it.
#
# `avm-pin dsh-upgrade` owns the policy (#263): the grammar, the refusals, the
# invocation scratch, both resolutions, the focused gate, the publication and the one
# signal notification. `--project` is the directory this script stands in, resolved
# once here; the caller's own words follow it unchanged.
set -euo pipefail

# The locator starts no program before the hand-over: the directory comes from the
# path this script was run by, and the writer's locator runs under this same
# interpreter. The dsh upgrade suite's refusals are confined to that (#333).
script=${BASH_SOURCE[0]}
case $script in
    */*) dir=${script%/*} ;;
    *) dir=. ;;
esac
dir=$(cd "${dir:-/}" && pwd -P)
root=$(cd "$dir/../../.." && pwd -P)
avm_pin=$("$BASH" "$root/script/build/avm-pin.sh") || {
    echo 'error: cannot locate avm-pin (the publisher)' >&2
    exit 1
}
exec "$avm_pin" dsh-upgrade --project "$dir" "$@"
