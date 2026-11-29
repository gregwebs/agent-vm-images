#!/usr/bin/env bash
# The handover proof for `avm-pin publish --owner`.
#
# After the five tool-layer upgrades `exec` the publisher, the shell that made the
# invocation scratch is gone, so its EXIT trap is gone with it and the publisher disposes
# of the scratch. That hands a recursive delete to a command-line argument, which is how
# a mistyped `--owner` would remove whatever it names. The proof is therefore content:
# this file writes a fresh random token into the scratch and prints it, and the caller
# passes the same token as `--owner-token`. The publisher removes the directory only when
# the marker holds that token, and reports (never removes) one that does not.
#
# The marker name, mode and grammar are the mirror of `handoverMarker` in
# cmd/avm-pin/publish.go; the shell suites exercise both sides of the exchange, so a drift
# stops the scratch being removed and turns their rows red.
#
# The threat is a mistyped `--owner`, not a capability boundary: the marker is a bearer
# value and the caller runs the process. It buys one thing — a directory nobody marked is
# never removed, and is reported instead.
#
# Usage:  token=$(hand_over_scratch "$work") || fail 'cannot record the handover'
HANDOVER_MARKER=.avm-pin-owner

hand_over_scratch() {
    local scratch=$1 token
    [ -d "$scratch" ] || return 1
    # 16 random bytes, hex, no separators. A stale token from an earlier run can never
    # authorise this one, even if a scratch path were reused.
    token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n') || return 1
    [ -n "$token" ] || return 1
    # 0600, so a token another user can read cannot be presented later; the publisher
    # refuses any other mode, more than one link, or another owner.
    (umask 077 && printf '%s\n' "$token" >"$scratch/$HANDOVER_MARKER") || return 1
    printf '%s\n' "$token"
}
