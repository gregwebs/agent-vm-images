#!/usr/bin/env bash
# Maintainer-host writer for the rust-dev example's committed toolchain closure (#102).
# The policy lives in `avm-pin rust-toolchain-upgrade`; this locator resolves the
# checkout it stands in and execs it.
set -euo pipefail
here=$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
writer=$(bash "$root/script/build/avm-pin.sh") || exit 1
exec "$writer" rust-toolchain-upgrade --root "$root" "$@"
