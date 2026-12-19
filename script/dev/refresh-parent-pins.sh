#!/usr/bin/env bash
# The maintainer entry point for the parent-pin refresh (ADR 0017). The policy
# lives in `avm-pin refresh-parent-pins`; this locator resolves the checkout it
# stands in and execs it.
set -euo pipefail
here=$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
writer=$(bash "$root/script/build/avm-pin.sh") || exit 1
exec "$writer" refresh-parent-pins --root "$root" "$@"
