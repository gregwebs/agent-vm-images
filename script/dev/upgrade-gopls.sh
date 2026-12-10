#!/usr/bin/env bash
# Maintainer-host writer for the go-dev example's committed gopls closure (#103).
#
# This is the only writer of examples/layers/go-dev/data/gopls-closure/ and of the
# example's ARG GOPLS_VERSION assertion. Ordinary builds verify those committed
# bytes; they never resolve a gopls version, regenerate the module graph or
# refresh a checksum. Every run stages the whole two-architecture closure with the
# layer's pinned Go and publishes the fixed destination list as one transaction.
# Rollback only ever restores or removes paths this run backed up or created.
#
# A run that changes the reviewed scope prints the complete proposal and refuses
# until a human supplies --review-determination YYYY-MM-DD --reviewer NAME for the
# day they actually reviewed it. The command never invents that date and never
# treats its own success as approval.
#
# Status: 0 published or unchanged; 1 failed (sources unchanged or fully
# restored); 2 usage; 3 undecided or incomplete recovery (the work directory is
# retained and printed); 128+N when a signal arrives and the sources were safely
# decided.
#
# The policy is `avm-pin gopls-upgrade` (#253): the grammar, the preflight, the
# in-process staging call, the proposal bind, the no-op decision, the publication
# and the one signal notification. This script locates that writer and hands the
# run to it; the path above stays because THIRD_PARTY_LICENSES names it.
set -euo pipefail

# The locator starts no program before the hand-over: the directory comes from the
# path this script was run by, and the writer's locator (`avm-pin.sh`) runs under
# this same interpreter. The gopls writer's refusals are confined to that (#333).
script=${BASH_SOURCE[0]}
case $script in
    */*) dir=${script%/*} ;;
    *) dir=. ;;
esac
dir=$(cd "${dir:-/}" && pwd -P)
root=$(cd "$dir/../.." && pwd -P)
avm_pin=$("$BASH" "$root/script/build/avm-pin.sh") || {
    echo 'error: cannot locate avm-pin (the publisher)' >&2
    exit 1
}
exec "$avm_pin" gopls-upgrade --root "$root" "$@"
