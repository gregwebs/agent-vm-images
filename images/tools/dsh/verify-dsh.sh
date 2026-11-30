#!/bin/sh
# Installed-payload gate for the dsh layer (bind-mounted, never COPYed).
#
# The policy is the `dsh-verify` subcommand of the composed helper: the exact version
# reports, the same-file PATH identity, the runtime probes, the bounded web readiness
# driver, the all-uid access audit and the `installed` status record all live there.
# This file is only the entry point the standard recipe runs.
#
# The helper's directory comes from the shared project module's `contract-dir` verb,
# never from a fixed build-mount path: that verb authorizes the directory whose code
# this gate executes, so an unset AGENT_VM_CONTRACT_DIR resolves to this checkout's or
# fixture's own copy instead of an unrelated mount.
set -eu

# A gate whose zero means "verified" must not reach zero another way. Help and version
# words are refused here, at 2, with this file's usage line, before the helper is resolved;
# the helper refuses them at 2 as well, so the two agree and the recipe passes no words.
#
# Deliberate divergence from the helper's grammar: this loop matches the word wherever it
# appears, including after a `--`, where the helper's parser would read `--help` as a
# positional word and refuse it for that reason instead. Both are status 2, and matching
# here is the point: the refusal must not depend on a helper this entry point has not
# resolved yet, and the diagnostic is this file's own.
for word in "$@"; do
    case "$word" in
        -h | --help | --version)
            echo "verify-dsh.sh: usage: verify-dsh.sh [--fixture-child-env NAME=VALUE]..." >&2
            exit 2
            ;;
    esac
done

PREFIX=${AGENT_VM_DSH_PREFIX:-/opt/agent-vm/dsh}
# The command the image links to the installed bin. The production value is fixed by
# the shared project module; a fixture prefix may point at its own fixture command.
COMMAND=${AGENT_VM_DSH_COMMAND:-/usr/local/bin/dsh}
status_dir=${AGENT_VM_INSTALL_STATUS_DIR:-/opt/agent-vm/install-status}

SOURCE=${AGENT_VM_DSH_SOURCE_DIR:-}
if [ -z "$SOURCE" ]; then
    SOURCE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
fi
PROJECT=$SOURCE/project.py
[ -f "$PROJECT" ] || {
    echo "  dsh: build helper is missing at $PROJECT" >&2
    exit 1
}
CONTRACT=$(python3 "$PROJECT" contract-dir "$PREFIX") || exit 1

# The caller's own argv is forwarded, and it comes first: this entry point's values
# below are the ones that take effect for every flag it names itself, because a later
# occurrence wins. So a caller word can add the fixture seam the gate accepts and can
# never redirect the payload, the command, the status record or the helper it executes.
exec "$CONTRACT/recipe-contract" dsh-verify \
    "$@" \
    --source "$SOURCE" \
    --contract "$CONTRACT" \
    --prefix "$PREFIX" \
    --command "$COMMAND" \
    --status-dir "$status_dir" \
    --dsh-version "${AGENT_VM_VERSION_DSH:-}" \
    --pnpm-version "${AGENT_VM_VERSION_PNPM:-}"
