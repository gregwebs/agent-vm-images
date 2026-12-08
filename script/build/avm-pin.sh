#!/usr/bin/env bash
# The one owner of the avm-pin build line, and the one rule for finding the writer.
#
# Prints an absolute binary path on stdout and nothing else. A checkout with
# cmd/avm-pin builds its own binary under the checkout's ignored scratch directory,
# with `go -C` so the caller's working directory — and therefore any relative path in
# its argv — keeps its meaning. A tree without cmd/avm-pin takes the binary its PATH
# names: that is the rule script/dev/upgrade-rust-toolchain.sh applied inline until
# #262, and the two maintenance suites still copy the tree without the command.
#
# --fixture builds the `example_fixture` variant to its own path. The two binaries are
# never the same file: a suite that published through the shipped one would prove
# nothing about the seams, and a maintainer run that quietly picked up the fixture
# build would be running code no image ever gets.
use() { echo 'usage: avm-pin.sh [--fixture]' >&2; }

fixture=false
case "${1:-}" in
    '') ;;
    --fixture) fixture=true ;;
    *) use; exit 2 ;;
esac
[ "$#" -le 1 ] || { use; exit 2; }

# No external locator: the directory comes from the path this script was run by, so
# the entry point that sources this rule starts no host tool before its hand-over (#333).
script=${BASH_SOURCE[0]}
case $script in
    */*) here=${script%/*} ;;
    *) here=. ;;
esac
here=$(CDPATH='' cd -- "${here:-/}" && pwd -P)
root=$(CDPATH='' cd -- "$here/../.." && pwd -P)

if [ ! -d "$root/cmd/avm-pin" ]; then
    if [ "$fixture" = true ]; then
        echo 'avm-pin.sh: --fixture needs a checkout with cmd/avm-pin' >&2
        exit 1
    fi
    path=$(command -v avm-pin) || {
        echo 'avm-pin.sh: this tree has no cmd/avm-pin and PATH names no avm-pin' >&2
        exit 1
    }
    case "$path" in
        /*) ;;
        *) path="$(pwd -P)/$path" ;;
    esac
    printf '%s\n' "$path"
    exit 0
fi

bin=$root/target/avm-pin-bin/avm-pin
mkdir -p "$root/target/avm-pin-bin"
if [ "$fixture" = true ]; then
    bin=$bin-fixture
    GOFLAGS=-mod=vendor go -C "$root" build -tags example_fixture -o "$bin" ./cmd/avm-pin || {
        echo 'avm-pin.sh: cannot build the fixture writer' >&2
        exit 1
    }
else
    GOFLAGS=-mod=vendor go -C "$root" build -o "$bin" ./cmd/avm-pin || {
        echo 'avm-pin.sh: cannot build the writer' >&2
        exit 1
    }
fi
printf '%s\n' "$bin"
