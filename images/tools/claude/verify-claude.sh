#!/bin/sh
# Build-time gate for the claude layer. Bind-mounted, never COPYed.
#
# Reached after install-claude.sh and the offline native setup: a hard failure
# already aborted the build, and a softened transport failure exited 0 having left
# an `absent-transport CODE` record and no command. The gate accepts that degraded
# state ONLY when the record is present; otherwise a missing command is a hard
# failure regardless of AGENT_INSTALL_SOFT_FAIL. On a real install it first
# re-verifies the committed payload, the native layout, the native state file and
# that the payload still names the auto-update switch without executing
# anything, then runs a bounded, status-checked `claude --version` (and the same
# check on the agent wrapper), requires the exact `<version> (Claude Code)`
# report, audits T5, and only then records `installed` (selection labels are not
# health).
set -eu

CONTRACT="${AGENT_VM_CONTRACT_DIR:-/tmp/recipe-contract}"
# Production prefix is the native installer's $HOME; the seam matches
# install-claude.sh and lets the host black-box test use a temp root.
prefix="${AGENT_VM_CLAUDE_PREFIX:-/opt/agent}"
claude_bin="$prefix/.local/bin/claude"
wrapper="${AGENT_VM_CLAUDE_WRAPPER:-/opt/agent-vm/bin/claude}"
want="${AGENT_VM_VERSION_CLAUDE:?verify-claude.sh needs AGENT_VM_VERSION_CLAUDE}"
payload="$prefix/.local/share/claude/versions/$want"
status_dir="${AGENT_VM_INSTALL_STATUS_DIR:-/opt/agent-vm/install-status}"
status="$status_dir/claude"

# The image disables background self-update with DISABLE_AUTOUPDATER (ADR 0013).
if [ "${DISABLE_AUTOUPDATER:-}" != 1 ]; then
    echo "  claude: DISABLE_AUTOUPDATER is not set to 1 in the build environment" >&2
    exit 1
fi

# The committed closure lives in the claude source directory. Production mounts it
# beside this hook; the explicit seam is what keeps a hook-only mount from silently
# pinning nothing.
if [ -n "${AGENT_VM_CLAUDE_SOURCE_DIR:-}" ]; then
    pin_dir="$AGENT_VM_CLAUDE_SOURCE_DIR"
else
    case "$0" in
        */*) pin_dir="${0%/*}" ;;
        *) pin_dir="." ;;
    esac
fi
[ -r "$pin_dir/pin.json" ] || {
    echo "  claude: no committed Claude pin at $pin_dir" >&2
    exit 1
}
# AGENT_VM_CLAUDE_EXPECTED_OWNER exists because the black-box suite cannot create a
# root-owned file; production never sets it (same rule as verify-agy.sh).
expected_owner="${AGENT_VM_CLAUDE_EXPECTED_OWNER:-0:0}"

# Path state via lstat: only a genuinely nonexistent command may be waved away
# by an absence record. A dangling symlink, a present-but-unusable file or a
# permission error on an ancestor is a contract violation, not an absence.
bin_state=0
"$CONTRACT/recipe-contract" install-status path-state "$claude_bin" || bin_state=$?
if [ "$bin_state" -eq 0 ]; then
    if "$CONTRACT/recipe-contract" install-status code "$status" >/dev/null 2>&1; then
        echo "  claude: ABSENT ($(cat "$status")); raw developer build only"
        exit 0
    fi
    echo "  claude: command missing with no valid absence record -- hard failure" >&2
    exit 1
fi
if [ "$bin_state" -eq 2 ]; then
    echo "  claude: cannot stat $claude_bin (permission/loop) -- hard failure" >&2
    exit 1
fi

# The payload and its layout are checked before the binary is executed, so a
# replaced or retargeted payload cannot pass by printing a good version line.
case "$(uname -m)" in
    x86_64|amd64) platform="linux-x64" ;;
    arm64|aarch64) platform="linux-arm64" ;;
    *)
        echo "  claude: unsupported architecture $(uname -m)" >&2
        exit 1
        ;;
esac
if ! "$CONTRACT/recipe-contract" claude-pin installed --pin-dir "$pin_dir" \
    --version "$want" --platform "$platform" --prefix "$prefix" \
    --owner "$expected_owner"; then
    echo "  claude: the installed payload or layout does not match the committed pin" >&2
    exit 1
fi
# A release that removes every mention of the switch would leave the build ENV
# inert while the env check above stayed green. Refuse a payload that no longer
# names it; this does not prove the updater reads it.
if ! LC_ALL=C grep -qF DISABLE_AUTOUPDATER "$payload"; then
    echo "  claude: the installed payload no longer names DISABLE_AUTOUPDATER -- refusing the payload" >&2
    exit 1
fi
if ! "$CONTRACT/recipe-contract" claude-pin native-state --prefix "$prefix"; then
    echo "  claude: the native state does not match what the image requires" >&2
    exit 1
fi

scratch=$(mktemp -d)
# shellcheck disable=SC2064
trap "rm -rf '$scratch'" EXIT INT TERM HUP
out="$scratch/out"
err="$scratch/err"

# Native first, then the agent wrapper: the build-time wrapper sees no
# /agent-vm-state, so it cannot seed during verification.
for subject in "$claude_bin" "$wrapper"; do
    label=claude
    [ "$subject" = "$claude_bin" ] || label='claude wrapper'
    status_code=0
    sh "$CONTRACT/run-report.sh" 60 "$out" "$err" "$subject" --version || status_code=$?
    if [ "$status_code" -ne 0 ]; then
        echo "  $label: --version exited $status_code; refusing to accept the report" >&2
        sed -n '1,10p' "$err" >&2
        exit 1
    fi
    # The report is exact bytes. An embedded NUL (or any other control byte) would
    # be silently erased by the command substitution below, canonicalizing a
    # corrupted report into an accepted one, so reject it before parsing.
    if [ "$(LC_ALL=C tr -d '\11\12\40-\176' <"$out" | wc -c | tr -d ' ')" != 0 ]; then
        echo "  $label: --version report contains non-printable bytes -- hard failure" >&2
        exit 1
    fi
    # stderr is captured but not the report. A version-shaped banner there is a
    # contradictory/duplicate report, not a harmless progress line, so reject it
    # instead of discarding it on exit 0. Other diagnostics remain allowed.
    if LC_ALL=C grep -Eq '^[0-9][0-9A-Za-z.+-]* \(Claude Code\)$' "$err"; then
        echo "  $label: --version printed a version report on stderr -- hard failure" >&2
        sed -n '1,10p' "$err" >&2
        exit 1
    fi
    got=$(sed -n '1s/^\(.*\) (Claude Code)$/\1/p' "$out")
    if [ -z "$got" ]; then
        echo "  $label: unrecognized --version output: $(sed -n '1p' "$out")" >&2
        exit 1
    fi
    if [ "$got" != "$want" ]; then
        echo "  $label: installed $got, layer pinned $want" >&2
        exit 1
    fi
    # The recorded transcript is a single version line; any other non-blank output
    # is an unrecognized format (e.g. a warning that merely embeds a version).
    lineno=0
    while IFS= read -r line || [ -n "$line" ]; do
        lineno=$((lineno + 1))
        [ "$lineno" -eq 1 ] && continue
        [ -z "$line" ] && continue
        echo "  $label: unexpected --version output on line $lineno: '$line'" >&2
        exit 1
    done <"$out"
    echo "  $label: $got (Claude Code)"
done

"$CONTRACT/recipe-contract" tool-access claude "$claude_bin"

mkdir -p "$status_dir"
printf 'installed\n' >"$status"
