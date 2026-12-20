#!/usr/bin/env bash
# CI entry point for the example-layer cold-build runner (ADR 0017: a host
# binary is reached through a `.sh` wrapper at a stable path). Unlike the
# selector, the runner changes to the checkout root before resolving a relative
# --evidence-dir, matching the retired shell runner.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH='' cd -- "$here/../.." && pwd)
build="$root/target/avm-ci-bin"
mkdir -p "$build"
GOFLAGS=-mod=vendor go -C "$root" build -o "$build/avm-ci" ./cmd/avm-ci
exec "$build/avm-ci" layer-build "$@"
