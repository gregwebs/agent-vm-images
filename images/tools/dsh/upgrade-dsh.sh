#!/usr/bin/env bash
# The dsh upgrade entry point: locate the one writer, then hand the run to it.
#
# `avm-pin dsh-upgrade` owns the policy (#263): the grammar, the refusals, the
# invocation scratch, both resolutions, the focused gate, the publication and the one
# signal notification. `--project` is the directory this script stands in, resolved
# once here; the caller's own words follow it unchanged.
set -euo pipefail

dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd "$dir/../../.." && pwd -P)
avm_pin=$(bash "$root/script/build/avm-pin.sh") || {
    echo 'error: cannot locate avm-pin (the publisher)' >&2
    exit 1
}
exec "$avm_pin" dsh-upgrade --project "$dir" "$@"
