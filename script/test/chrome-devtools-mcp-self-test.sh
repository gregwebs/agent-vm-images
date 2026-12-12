#!/usr/bin/env bash
# The chrome-devtools-mcp helper's own refusals, on the host (#343).
#
# `script/test/chrome-example.sh`'s y16/y17 parse `manager runtime overrides are
# unsupported: <KEY>`, but only through a docker sentinel run: that is the native
# image leg, and `script/test/contracts.sh` runs without a daemon. The helper's
# `cmd_resolve` calls `reject_ambient` before `private_state`, so the same bytes are
# reachable by running the shipped script directly with one name set.
#
# The ordering is asserted, not assumed. A run that reaches `private_state` makes a
# `mktemp -d` work directory and its own cleanup trap removes it again, so a leftover
# directory would prove nothing; the recorder planted on PATH does. Nothing below
# stubs the guard's own tools: the refusal still runs the shipped `awk`.
#
# The case drives `resolve` and not `install`: `cmd_install`'s root check comes
# first, so a non-root run dies on `install must run as root` and never reaches the
# guard.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
HELPER="$ROOT/examples/layers/chrome-devtools/chrome-devtools-mcp.sh"
# The helper is a delivered /bin/sh body and is not executable in the checkout, so
# the case runs it through the interpreter its shebang names.
SH_BIN=${SH:-/bin/sh}
[ -f "$HELPER" ] || { echo "chrome-devtools-mcp self-test: missing $HELPER" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/chrome-devtools-mcp-self-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() { echo "chrome-devtools-mcp self-test: $*" >&2; exit 1; }
cases=0

# `private_state` is the helper's only early `mktemp -d` caller; the recorder keeps
# the record outside the helper's own TMPDIR so its cleanup cannot erase it.
bin=$work/bin
mkdir -p "$bin"
real_mktemp=$(command -v mktemp)
printf '#!/bin/sh\necho reached >>"%s"\nexec "%s" "$@"\n' "$work/mktemp.log" "$real_mktemp" >"$bin/mktemp"
chmod +x "$bin/mktemp"

for assignment in 'NODE_OPTIONS=--require=/tmp/evil.js' 'NODE_PATH=/tmp' \
    'BUN_OPTIONS=--preload=/tmp/evil.js'; do
    name=${assignment%%=*}
    # TMPDIR is where private_state's `mktemp -d` would land, and the target is the
    # operand a run that got past the guard would read.
    tmpdir=$work/tmp-$name
    target=$work/target-$name
    mkdir -p "$tmpdir" "$target"
    set +e
    err=$(env -i "PATH=$bin:/usr/bin:/bin" "TMPDIR=$tmpdir" "$assignment" \
        "$SH_BIN" "$HELPER" resolve "$target" 2>&1 >/dev/null)
    status=$?
    set -e
    [ ! -s "$work/mktemp.log" ] ||
        fail "$name: private_state was reached before the refusal, got: $err"
    [ "$status" -eq 1 ] || fail "$name: expected status 1, got $status: $err"
    [ "$err" = "manager runtime overrides are unsupported: $name" ] ||
        fail "$name: expected the runtime-override refusal, got: $err"
    [ -z "$(find "$tmpdir" -mindepth 1 -print -quit)" ] ||
        fail "$name: the refusal created state under TMPDIR: $(find "$tmpdir" -mindepth 1)"
    [ -z "$(find "$target" -mindepth 1 -print -quit)" ] ||
        fail "$name: the refusal wrote into the resolve directory"
    cases=$((cases + 1))
    echo "chrome-devtools-mcp self-test: $name refused before any state PASS"
done

echo "chrome-devtools-mcp self-test passed ($cases cases)"
