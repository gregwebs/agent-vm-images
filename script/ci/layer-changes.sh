#!/usr/bin/env bash
# CI entry point for the example-layer selector (ADR 0017: a host binary is
# reached through a `.sh` wrapper at a stable path). The wrapper compiles rather
# than using `go run`, because `go run` rewrites a child's exit status to 1 and
# this selector's statuses are its contract. `go -C` builds from the checkout
# without changing the caller's working directory, so relative path arguments
# keep the meaning they had for the caller.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH='' cd -- "$here/../.." && pwd)
build="$root/target/avm-ci-bin"
mkdir -p "$build"
GOFLAGS=-mod=vendor go -C "$root" build -o "$build/avm-ci" ./cmd/avm-ci
exec "$build/avm-ci" layer-changes "$@"
