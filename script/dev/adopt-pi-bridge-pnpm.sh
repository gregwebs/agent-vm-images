#!/usr/bin/env bash
# The maintainer entry point for the initial Pi/bridge pnpm adoption (ADR 0017).
set -euo pipefail
here=$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
writer=$(bash "$root/script/build/avm-pin.sh") || exit 1
exec "$writer" adopt-pi-bridge-pnpm --root "$root" "$@"
