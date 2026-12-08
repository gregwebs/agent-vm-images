#!/usr/bin/env bash
# Bump the pinned pi-antigravity version and publish the four reviewed inputs
# plus one central Dockerfile label in a single transaction. See
# images/tools/README.md and images/tools/pi/README.md.
#
# Host-side only. The Dockerfile COPYs only the four inputs from this directory,
# so this file never reaches the image. Run it as `bash upgrade-antigravity.sh`: like
# every file under images/tools/ it is committed 0644 and run with `bash`.
#
# The graph comes from the authenticated base pnpm 11.11.0 through
# prepare-lock.sh's DEVELOPER-ONLY `--refresh-lock`: it seeds the existing pnpm
# lock, including for an equal selection, so an incremental maintenance refresh
# stays incremental. `script/build/npm-pin.sh` is a tag query only and there is
# no npm view refill: all retention/integrity comes from the pnpm lock and the
# confirmed archive conversion.
#
# pi-antigravity declares the image's own Pi packages as peers, so the new ranges
# are printed from the NORMALIZED GRAPH for the reviewer. It is information only:
# no range evaluator and no automatic peer changes.
#
# A version whose publish carries no provenance attestation is refused by the
# reviewed no-downgrade policy. 0.11.0 is installed through the dated, reviewed
# `trustPolicyExclude` exception recorded in ADR 0016; a bump to a version that
# again needs one is a review stop, not an edit to this script.
set -euo pipefail

PACKAGE=pi-antigravity

usage() {
    cat <<EOF
Usage: bash images/tools/pi/antigravity/upgrade-antigravity.sh [VERSION]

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
    echo 'error: the developer antigravity upgrade cannot run in GitHub Actions' >&2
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

work=$(mktemp -d "${TMPDIR:-/tmp}/antigravity-upgrade.XXXXXX")
work=$(cd "$work" && pwd -P)
keep_recovery=false
trap 'if [ "$keep_recovery" = false ]; then rm -rf "$work"; fi' EXIT

mkdir -p "$work/antigravity" "$work/pnpm"
for input in package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256; do
    cp -p "$DIR/$input" "$work/antigravity/$input"
done
cp -p "$REPO_ROOT/images/pnpm/pin.json" "$work/pnpm/pin.json"
cp -p "$REPO_ROOT/images/standard/Dockerfile" "$work/Dockerfile"

export AGENT_VM_FIXTURE_ROOT=$work
export AGENT_VM_ANTIGRAVITY_WORK_DIR=$work
if [ -z "${AGENT_VM_CONTRACT_DIR-}" ]; then
    context=$(bash "$REPO_ROOT/script/build/recipe-contract.sh" --native) || {
        echo 'error: cannot build the native recipe-contract helper' >&2
        exit 1
    }
    export AGENT_VM_CONTRACT_DIR="$context/out"
fi
CONTRACT=$(python3 "$PROJECT" --consumer antigravity contract-dir "$work/antigravity") || exit 1
"$CONTRACT/recipe-contract" pnpm-lock check antigravity "$work/antigravity"

if [ -z "${AGENT_VM_FIXTURE_PNPM-}" ]; then
    manager_json=$(python3 "$REPO_ROOT/images/tools/pnpm-host-manager.py" --consumer antigravity "$work/antigravity") || {
        echo 'error: cannot acquire the authenticated 11.11.0 distribution' >&2
        exit 1
    }
    AGENT_VM_ANTIGRAVITY_PNPM_PACKAGE=$(printf '%s' "$manager_json" | jq -r .package)
    AGENT_VM_ANTIGRAVITY_PNPM_ARCHIVE=$(printf '%s' "$manager_json" | jq -r .archive)
    AGENT_VM_ANTIGRAVITY_NODE=$(command -v node)
    export AGENT_VM_ANTIGRAVITY_PNPM_PACKAGE AGENT_VM_ANTIGRAVITY_PNPM_ARCHIVE \
        AGENT_VM_ANTIGRAVITY_NODE
fi

echo "==> refreshing the seeded pnpm graph for ${version}"
status=0
sh "$DIR/prepare-lock.sh" "$work/antigravity" "$version" --refresh-lock || status=$?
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

staged=$(jq -r --arg p "$PACKAGE" '.dependencies[$p]' "$work/antigravity/package.json")
[ "$staged" = "$version" ] || {
    echo "error: staged manifest pins ${staged}, expected ${version}" >&2
    exit 1
}
"$CONTRACT/recipe-contract" pnpm-lock check antigravity "$work/antigravity" || {
    echo 'error: the staged inputs failed pinned-input validation' >&2
    exit 1
}
graph=$("$CONTRACT/recipe-contract" pnpm-lock graph antigravity "$work/antigravity") || {
    echo 'error: the staged inputs failed graph projection' >&2
    exit 1
}

set_version_label "$work/Dockerfile" pi-antigravity AGENT_VERSION_PI_ANTIGRAVITY "$version"
grep -Fq "org.agent-vm.version.pi-antigravity=\"\${AGENT_VERSION_PI_ANTIGRAVITY:-${version}}\"" "$work/Dockerfile" || {
    echo "error: the staged Dockerfile pi-antigravity label does not mirror ${version}" >&2
    exit 1
}

# Read the declared peer ranges out of the normalized graph, not out of an npm lock
# path: after this migration there is no npm project lock to consult, and the graph is
# the only reviewed projection. Information only -- the range grammar is the registry's,
# so this neither evaluates nor rewrites it. The ranges are resolved here because the
# report is written before the publisher takes the process over.
pi_pin=$(jq -r '.dependencies["@earendil-works/pi-coding-agent"]' "$DIR/../package.json")
pi_ai_pin=$(printf '%s' "$graph" | jq -r --arg n '@earendil-works/pi-ai' \
    '[.packages[] | select(.id.name == "pi-antigravity") | (.peers[$n] // empty)] | first // empty')
peer=$(printf '%s' "$graph" | jq -r --arg n '@earendil-works/pi-coding-agent' \
    '[.packages[] | select(.id.name == "pi-antigravity") | (.peers[$n] // empty)] | first // empty')

cat >"$work/report.txt" <<EOF
==> pinned ${PACKAGE}@${version}; four inputs and the parent Dockerfile LABEL updated
==> peer @earendil-works/pi-coding-agent: ${peer:-<none>} (image pins ${pi_pin}; check compatibility)
==> peer @earendil-works/pi-ai: ${pi_ai_pin:-<none>}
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
    "$work/antigravity/package.json" "$DIR/package.json" \
    "$work/antigravity/pnpm-lock.yaml" "$DIR/pnpm-lock.yaml" \
    "$work/antigravity/pnpm-workspace.yaml" "$DIR/pnpm-workspace.yaml" \
    "$work/antigravity/pnpm-inputs.sha256" "$DIR/pnpm-inputs.sha256" \
    "$work/Dockerfile" "$REPO_ROOT/images/standard/Dockerfile"
