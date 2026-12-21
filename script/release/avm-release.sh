#!/usr/bin/env bash
# The one owner of the avm-release build line. Stable entry points under
# script/release exec this wrapper, which compiles the host binary under the
# checkout's ignored target directory and preserves the caller's cwd for
# relative path arguments. The binary is staged under a per-output lock and
# published by rename so a concurrent direct caller never sees a partial file.
set -euo pipefail

script=${BASH_SOURCE[0]}
case $script in
    */*) here=${script%/*} ;;
    *) here=. ;;
esac
here=$(CDPATH='' cd -- "${here:-/}" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)
bin="$root/target/avm-release-bin/avm-release"

print_only=false
if [ "${1:-}" = "--print-binary" ]; then
    print_only=true
    shift
fi

if [ -d "$root/cmd/avm-release" ]; then
    # shellcheck source=/dev/null
    . "$root/script/build/build-publication.sh"
    mkdir -p "$root/target/avm-release-bin"
    AVM_BUILD_STAGE="$bin.stage.$$"
    trap avm_build_cleanup EXIT
    avm_build_lock_acquire "$bin.publish-lock" || {
        echo 'avm-release.sh: cannot lock the release build' >&2
        exit 1
    }
    rm -f "$AVM_BUILD_STAGE"
    if ! GOFLAGS=-mod=vendor go -C "$root" build -o "$AVM_BUILD_STAGE" ./cmd/avm-release; then
        echo 'avm-release.sh: cannot build the release program' >&2
        exit 1
    fi
    mv -f "$AVM_BUILD_STAGE" "$bin"
    AVM_BUILD_STAGE=''
    avm_build_lock_release
elif [ ! -x "$bin" ]; then
    if command -v avm-release >/dev/null 2>&1; then
        bin=$(command -v avm-release)
    else
        echo 'avm-release.sh: this tree has no cmd/avm-release and no built avm-release binary' >&2
        exit 1
    fi
fi

if [ "$print_only" = true ]; then
    printf '%s\n' "$bin"
    exit 0
fi
exec "$bin" "$@"
