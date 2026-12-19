#!/usr/bin/env bash
# The maintainer entry point for the repository base-input generator and drift
# gate (ADR 0017). The policy lives in `avm-pin base-inputs`; this only locates
# the binary and passes the checkout it stands in.
set -euo pipefail
here=$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
writer=$(bash "$root/script/build/avm-pin.sh") || exit 1
exec "$writer" base-inputs --root "$root" "$@"
