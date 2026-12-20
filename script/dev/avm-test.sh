#!/usr/bin/env bash
# The entry point for the shared fixture builders (ADR 0017: a host binary is
# reached through a `.sh` wrapper at a stable path). See pin-artifact.sh for why
# this compiles instead of using `go run`, and why the binary lives in the checkout.
#
# Two kinds of caller, one builder: the bumper suite
# (script/test/pinsuite/agentversions) needs the same synthetic release bytes each pin
# suite builds for itself, so the closure it serves to a writer is the closure the
# suites check against, and the Claude hook and vendored-installer suites need the
# signer, ELF blob and closure primitives their per-case fixtures are made of.
#
# Every path argument is refused unless it is absolute, because this wrapper chdirs
# before exec: a relative path would name a different tree here than it did for the
# caller.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH='' cd -- "$here/../.." && pwd)
build="$root/target/avm-test-bin"
# shellcheck source=/dev/null
. "$root/script/build/build-publication.sh"
mkdir -p "$build"
AVM_BUILD_STAGE="$build/avm-test.stage.$$"
trap avm_build_cleanup EXIT
avm_build_lock_acquire "$build/avm-test.publish-lock" || {
    echo 'avm-test.sh: cannot lock the fixture builder build' >&2
    exit 1
}
rm -f "$AVM_BUILD_STAGE"
cd "$root"
go build -o "$AVM_BUILD_STAGE" ./cmd/avm-test
mv -f "$AVM_BUILD_STAGE" "$build/avm-test"
AVM_BUILD_STAGE=''
avm_build_lock_release
exec "$build/avm-test" "$@"
