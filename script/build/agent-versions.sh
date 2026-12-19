#!/usr/bin/env bash
# The maintainer entry point for the single-slot installer bumper (ADR 0017: a
# host binary is reached through a `.sh` wrapper at a stable path). The policy
# lives in `avm-pin agent-versions`; this only locates the binary and passes the
# checkout it stands in.
set -euo pipefail
here=$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
writer=$(bash "$root/script/build/avm-pin.sh") || exit 1
exec "$writer" agent-versions --root "$root" "$@"
