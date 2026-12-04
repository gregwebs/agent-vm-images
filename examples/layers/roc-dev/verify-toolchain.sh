#!/usr/bin/env bash
# Post-install sanity for the roc-dev image. Runs from the Dockerfile as
# `RUN --network=none` with the verifier bundle mounted at /run/roc-verify, and
# standalone from a checkout on a host whose /opt/roc layout matches the image's:
# the fixtures are data/smoke/ beside this script in both places.
#
# It checks the installed state first (owner and mode of every installed path,
# so a non-root guest cannot write the compiler), then invokes `roc` as the guest
# PATH resolves it, and makes it do real work on a committed module that needs no
# platform: `fmt --check`, `check` and `test` must pass, and the language server
# must answer `initialize` and `shutdown` with exactly the reviewed responses. A
# binary that prints a version but cannot analyse code fails the build here
# instead of in a guest.
#
# What it does not prove: `roc build` and `roc run` of an app. Both need the
# app's platform, which roc downloads from the URL the app header names, and this
# step has no network. The version string is metadata the binary prints, not
# authentication; the installer's digest check is the only authentication.
#
# Environment:
#   ROC_VERSION  required; the release the layer installed
#
# This is one of the layer's four shell surfaces where ADR-0017 points at Go;
# examples/layers/README.md, "Why this layer keeps shell where ADR 0017 points at
# Go", records the deviation and the operator sign-off it needs.
set -euo pipefail

: "${ROC_VERSION:?ROC_VERSION must be set to the pinned release}"
VERIFY_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixture=$VERIFY_DIR/data/smoke/Smoke.roc
fail() { echo "verify-toolchain: $*" >&2; exit 1; }

# Installed state, at the fixed paths the Dockerfile's PATH names.
for entry in '/opt/roc 0:0 755' '/opt/roc/bin 0:0 755' '/opt/roc/bin/roc 0:0 755' \
    '/opt/roc/LICENSE 0:0 644' '/opt/roc/legal_details 0:0 644'; do
    read -r path want_owner want_mode <<<"$entry"
    got=$(stat -c '%u:%g %a' "$path") || fail "$path is missing"
    [ "$got" = "$want_owner $want_mode" ] || fail "$path is $got, not $want_owner $want_mode"
done
[ "$(command -v roc)" = /opt/roc/bin/roc ] ||
    fail 'PATH does not resolve roc to /opt/roc/bin/roc'

# Each tool's output is captured before it is matched, never piped into
# `grep -q`, so an early grep exit cannot SIGPIPE the tool into a false failure.
version=$(roc version)
[ "$version" = "Roc compiler version ${ROC_VERSION}" ] ||
    fail "roc version printed '$version', not the pinned ${ROC_VERSION}"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# roc caches compiled modules under $XDG_CACHE_HOME/roc (else $HOME/.cache/roc);
# both point at scratch so nothing is baked into the image, and every run below
# is a cold one. The fixture is read in place: roc writes nothing beside it.
export HOME="$work/home" XDG_CACHE_HOME="$work/cache"
mkdir -p "$HOME" "$XDG_CACHE_HOME"

roc fmt --check "$fixture"
# A warning alone exits 2, so a clean exit is "no errors and no warnings".
roc check "$fixture"
# A module whose expects were not found reports `All (0) tests passed` and exits
# 0, so success is not enough: the run must report the fixture's own expect count.
expects=$(grep -c '^expect ' "$fixture") || fail "$fixture carries no top-level expect"
test_output=$(roc test "$fixture")
printf '%s\n' "$test_output"
grep -Eq "^All \(${expects}\) tests passed( |\$)" <<<"$test_output" ||
    fail "roc test did not report ${expects} passing expect(s)"

# The language server, through pipes only: initialize, initialized, shutdown and
# exit, framed as the LSP base protocol requires. The exit status proves little
# here -- the server also exits 0 on empty input -- so its whole stdout must equal
# the reviewed responses byte for byte: the initialize result this release
# returns for this request (data/smoke/lsp-initialize.json; identical on every
# measured run), then shutdown's null result, each with its exact CRLF header and
# nothing after. A field-by-field match would accept a truncated or wrong-server
# reply, and bash cannot hold a NUL, so the bytes are compared with cmp, not read
# into variables. shutdown and exit carry no `params` member: 0.1.0 answers
# `"params":null` with "invalid request".
export LC_ALL=C
# LC_ALL=C makes ${#1} a byte count, which is what Content-Length counts.
lsp_frame() { printf 'Content-Length: %d\r\n\r\n%s' "${#1}" "$1"; }
# The reviewed result is stored as exactly one line: its JSON, then one LF. That
# form is checked, not normalised -- bash would drop a NUL and strip any number of
# final newlines -- and the body is copied byte for byte, never through a variable.
golden=$VERIFY_DIR/data/smoke/lsp-initialize.json
golden_size=$(wc -c <"$golden")
if [ "$(wc -l <"$golden")" -ne 1 ] || [ "$(tail -c 1 "$golden" | od -An -tx1 | tr -d ' \n')" != 0a ]; then
    fail "$golden is not one line ending in a single LF"
fi
[ "$(tr -d '\r\000' <"$golden" | wc -c)" -eq "$golden_size" ] || fail "$golden carries a CR or NUL"
{
    printf 'Content-Length: %d\r\n\r\n' "$((golden_size - 1))"
    head -c "$((golden_size - 1))" "$golden"
    lsp_frame '{"jsonrpc":"2.0","id":2,"result":null}'
} >"$work/lsp.expected"
# --kill-after: a server that ignores TERM is still stopped (status 137).
lsp_status=0
{
    lsp_frame '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":null,"rootUri":null,"capabilities":{}}}'
    lsp_frame '{"jsonrpc":"2.0","method":"initialized","params":{}}'
    lsp_frame '{"jsonrpc":"2.0","id":2,"method":"shutdown"}'
    lsp_frame '{"jsonrpc":"2.0","method":"exit"}'
} | timeout --kill-after=5 60 roc experimental-lsp >"$work/lsp.out" 2>"$work/lsp.err" || lsp_status=$?
[ "$lsp_status" -eq 0 ] || { cat "$work/lsp.err" >&2; fail "roc experimental-lsp exited $lsp_status"; }
cmp "$work/lsp.expected" "$work/lsp.out" >&2 || {
    cat -v "$work/lsp.out" >&2
    echo >&2
    # The exact bytes (first 64 KiB), which the README's bump procedure decodes to
    # review a changed reply.
    echo "verify-toolchain: actual language-server stdout ($(wc -c <"$work/lsp.out") bytes), base64: $(head -c 65536 "$work/lsp.out" | base64 -w0)" >&2
    fail 'the language server did not send exactly the reviewed initialize and shutdown responses'
}

echo "== roc-dev layer sanity OK =="
