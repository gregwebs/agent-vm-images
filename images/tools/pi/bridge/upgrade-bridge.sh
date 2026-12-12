#!/usr/bin/env bash
# Bump the pinned pi-claude-bridge version and publish the four reviewed inputs
# plus one central Dockerfile label in a single transaction. See
# images/tools/README.md ("The bridge packages") and images/tools/pi/README.md.
#
# Host-side only. The Dockerfile COPYs only the four inputs from this directory,
# so this file never reaches the image. Run it as `bash upgrade-bridge.sh`: like
# every file under images/tools/ it is committed 0644 and run with `bash`.
#
# The graph comes from the authenticated base pnpm 11.11.0 through
# prepare-lock.sh's DEVELOPER-ONLY `--refresh-lock`: it seeds the existing pnpm
# lock, including for an equal selection, so an incremental maintenance refresh
# stays incremental. `script/build/npm-pin.sh` is a tag query only (PR 4 retires
# that seam) and there is no npm view refill: all retention/integrity comes from
# the pnpm lock and the confirmed archive conversion.
#
# The bridge declares the image's own Pi as a peer, so the new range is printed
# from the NORMALIZED GRAPH (not from an npm lock path) for the reviewer. It is
# information only: no range evaluator and no automatic peer changes.
set -euo pipefail

PACKAGE=pi-claude-bridge

usage() {
    cat <<EOF
Usage: bash images/tools/pi/bridge/upgrade-bridge.sh [VERSION]

Pin ${PACKAGE} to VERSION, an exact version or a dist-tag. The default is the
registry's \`latest\` dist-tag cooled by AGENT_VM_RELEASE_COOLDOWN_DAYS (7), so a
same-day release is never adopted implicitly. Publishes package.json, pnpm-lock.yaml,
pnpm-workspace.yaml, pnpm-inputs.sha256 and the central Dockerfile LABEL.
EOF
}

case "${1:-}" in
    -h | --help)
        usage
        exit 0
        ;;
esac
if [ $# -gt 1 ]; then
    usage >&2
    exit 2
fi

# The names are stated here rather than read from pnpmenv's list: this host-side script
# reads its own parameters before any Go or Node process exists, and
# script/test/upgrade-scripts.sh's bridge-upgrade-runtime-injection case reddens when
# this line goes. The sibling pi case does not reach this copy: both scripts print the
# same sentence, so a row driving upgrade-pi.sh is satisfied by that script's own line.
[ -z "${NODE_OPTIONS-}${NODE_PATH-}${BUN_OPTIONS-}" ] || {
    echo 'error: runtime injection is unsupported' >&2
    exit 1
}

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$DIR/../../../.." && pwd -P)"
# shellcheck source=/dev/null
. "$REPO_ROOT/script/build/npm-pin.sh"
# shellcheck source=/dev/null
. "$REPO_ROOT/script/build/dockerfile-label.sh"
# shellcheck source=/dev/null
. "$REPO_ROOT/script/build/publication-handover.sh"
if [ "${GITHUB_ACTIONS-}" = true ] && [ -z "${AGENT_VM_FIXTURE_PNPM-}" ]; then
    echo 'error: the developer bridge upgrade cannot run in GitHub Actions' >&2
    exit 1
fi

require_tools jq node python3
# The publisher, located before any staging: a run that cannot build it must fail
# before it spends the graph work below.
AVM_PIN=$(bash "$REPO_ROOT/script/build/avm-pin.sh") || {
    echo 'error: cannot locate avm-pin (the publisher)' >&2
    exit 1
}
PROJECT="$REPO_ROOT/images/tools/pnpm-project.py"
[ "$(jq -r .packageManager "$DIR/package.json")" = 'pnpm@11.11.0' ] || {
    echo 'error: packageManager disagrees with the reviewed base pin' >&2
    exit 1
}

current=$(jq -r --arg p "$PACKAGE" '.dependencies[$p]' "$DIR/package.json")

version_arg="${1:-}"
version=$(resolve_npm_version "$PACKAGE" "$version_arg")
if [ -z "$version_arg" ]; then
    echo "==> latest ${PACKAGE} is ${version}"
fi

echo "==> pinning ${PACKAGE}: ${current} -> ${version}"

work=$(mktemp -d "${TMPDIR:-/tmp}/bridge-upgrade.XXXXXX")
work=$(cd "$work" && pwd -P)
keep_recovery=false
trap 'if [ "$keep_recovery" = false ]; then rm -rf "$work"; fi' EXIT

mkdir -p "$work/bridge" "$work/pnpm"
for input in package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256; do
    cp -p "$DIR/$input" "$work/bridge/$input"
done
cp -p "$REPO_ROOT/images/pnpm/pin.json" "$work/pnpm/pin.json"
cp -p "$REPO_ROOT/images/standard/Dockerfile" "$work/Dockerfile"

export AGENT_VM_FIXTURE_ROOT=$work
export AGENT_VM_BRIDGE_WORK_DIR=$work
if [ -z "${AGENT_VM_CONTRACT_DIR-}" ]; then
    context=$(bash "$REPO_ROOT/script/build/recipe-contract.sh" --native) || {
        echo 'error: cannot build the native recipe-contract helper' >&2
        exit 1
    }
    export AGENT_VM_CONTRACT_DIR="$context/out"
fi
CONTRACT=$(python3 "$PROJECT" --consumer bridge contract-dir "$work/bridge") || exit 1
"$CONTRACT/recipe-contract" pnpm-lock check bridge "$work/bridge"

if [ -z "${AGENT_VM_FIXTURE_PNPM-}" ]; then
    manager_json=$(python3 "$REPO_ROOT/images/tools/pnpm-host-manager.py" --consumer bridge "$work/bridge") || {
        echo 'error: cannot acquire the authenticated 11.11.0 distribution' >&2
        exit 1
    }
    AGENT_VM_BRIDGE_PNPM_PACKAGE=$(printf '%s' "$manager_json" | jq -r .package)
    AGENT_VM_BRIDGE_PNPM_ARCHIVE=$(printf '%s' "$manager_json" | jq -r .archive)
    AGENT_VM_BRIDGE_NODE=$(command -v node)
    export AGENT_VM_BRIDGE_PNPM_PACKAGE AGENT_VM_BRIDGE_PNPM_ARCHIVE AGENT_VM_BRIDGE_NODE
fi

echo "==> refreshing the seeded pnpm graph for ${version}"
status=0
sh "$DIR/prepare-lock.sh" "$work/bridge" "$version" --refresh-lock || status=$?
case $status in
    0) ;;
    3)
        keep_recovery=true
        echo "error: preparation rollback is incomplete; recovery material retained at $work" >&2
        exit 3
        ;;
    *)
        echo "error: preparation failed; the committed inputs are unchanged" >&2
        exit 1
        ;;
esac

staged=$(jq -r --arg p "$PACKAGE" '.dependencies[$p]' "$work/bridge/package.json")
[ "$staged" = "$version" ] || {
    echo "error: staged manifest pins ${staged}, expected ${version}" >&2
    exit 1
}
"$CONTRACT/recipe-contract" pnpm-lock check bridge "$work/bridge" || {
    echo 'error: the staged inputs failed pinned-input validation' >&2
    exit 1
}
graph=$("$CONTRACT/recipe-contract" pnpm-lock graph bridge "$work/bridge") || {
    echo 'error: the staged inputs failed graph projection' >&2
    exit 1
}

set_version_label "$work/Dockerfile" pi-claude-bridge AGENT_VERSION_PI_CLAUDE_BRIDGE "$version"
grep -Fq "org.agent-vm.version.pi-claude-bridge=\"\${AGENT_VERSION_PI_CLAUDE_BRIDGE:-${version}}\"" "$work/Dockerfile" || {
    echo "error: the staged Dockerfile pi-claude-bridge label does not mirror ${version}" >&2
    exit 1
}

# Read the declared peer range out of the normalized graph, not out of an npm lock
# path: after this migration there is no npm project lock to consult, and the graph is
# the only reviewed projection. Information only -- the range grammar is the
# registry's, so this neither evaluates nor rewrites it. The ranges are resolved here
# because the report is written before the publisher takes the process over.
pi_pin=$(jq -r '.dependencies["@earendil-works/pi-coding-agent"]' "$DIR/../package.json")
peer=$(printf '%s' "$graph" | jq -r --arg n '@earendil-works/pi-coding-agent' \
    '[.packages[] | select(.id.name == "pi-claude-bridge") | (.peers[$n] // empty)] | first // empty')

cat >"$work/report.txt" <<EOF
==> pinned ${PACKAGE}@${version}; four inputs and the parent Dockerfile LABEL updated
==> peer @earendil-works/pi-coding-agent: ${peer:-<none>} (image pins ${pi_pin}; check compatibility)
Next:
  bash script/test/contracts.sh
  bash images/build.sh standard
  bash script/test/standard-image.sh agent-vm-base:local agent-vm-standard:local
  Review the central Dockerfile and the owning four-input diff; see CONTRIBUTING.md.
EOF
# exec, not a child call: the publisher then owns every window from the first backup to
# its exit, including the ones between a child's return and the decision. $work is
# handed over as this invocation's own scratch (removed on a decided outcome, retained
# and printed otherwise), and the success lines travel in --report so they cannot be
# printed after a signal decided something else.
owner_token=$(hand_over_scratch "$work") || fail 'cannot record the scratch handover'
exec "$AVM_PIN" publish --root "$REPO_ROOT" --owner "$work" \
    --owner-token "$owner_token" --report "$work/report.txt" \
    "$work/bridge/package.json" "$DIR/package.json" \
    "$work/bridge/pnpm-lock.yaml" "$DIR/pnpm-lock.yaml" \
    "$work/bridge/pnpm-workspace.yaml" "$DIR/pnpm-workspace.yaml" \
    "$work/bridge/pnpm-inputs.sha256" "$DIR/pnpm-inputs.sha256" \
    "$work/Dockerfile" "$REPO_ROOT/images/standard/Dockerfile"
