#!/usr/bin/env bash
# Stage owning inputs and publish them together; retain incomplete rollback material.
set -euo pipefail

PACKAGE=@openchamber/opencode-claude

usage() {
    cat <<EOF
Usage: bash images/tools/opencode/plugins/upgrade-plugins.sh [VERSION]

Pin ${PACKAGE} to VERSION, an exact version. The default is the registry's
\`latest\` dist-tag cooled by AGENT_VM_RELEASE_COOLDOWN_DAYS (7), so a same-day
release is never adopted implicitly. Updates package.json, pnpm-lock.yaml and the
reviewed pnpm input pins beside this script.

The image holds this plugin at 1.4.1: upstream deprecates every release from 1.4.2
and the reviewed OpenCode host stays at v2.1.4, so a VERSION past 1.4.1 is a
migration decision (images/tools/opencode/README.md), not a bump.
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

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$DIR/../../../.." && pwd)"
# require_tools, the release cooldown and select_cooldown_version come from
# npm-pin.sh; resolve_npm_version is deliberately unused here because this plugin
# path queries with `pnpm view`, never npm.
. "$REPO_ROOT/script/build/npm-pin.sh"
. "$REPO_ROOT/script/build/dockerfile-label.sh"
# shellcheck source=/dev/null
. "$REPO_ROOT/script/build/publication-handover.sh"

require_tools jq pnpm node
[ "${GITHUB_ACTIONS:-}" != true ] || { echo 'refusing GitHub Actions' >&2; exit 1; }
# The publisher, located before any staging: a run that cannot build it must fail
# before it spends the graph work below.
AVM_PIN=$(bash "$REPO_ROOT/script/build/avm-pin.sh") || {
    echo 'cannot locate avm-pin (the publisher)' >&2
    exit 1
}

current=$(jq -r --arg p "$PACKAGE" '.dependencies[$p]' "$DIR/package.json")

work=$(mktemp -d)
# The trap covers the run that ends before the publisher takes $work over; once the
# publication is `exec`ed, no trap of this shell exists to run, and the publisher
# disposes of $work itself.
trap 'rm -rf "$work"' EXIT
context=$(bash "$REPO_ROOT/script/build/recipe-contract.sh" --native) ||
    { echo 'cannot build the native recipe-contract helper' >&2; exit 1; }
CONTRACT="$context/out"
# Reject preload injection before any Node process (pnpm, check-lock.mjs) starts.
# The names are stated here rather than read from pnpmenv's list: this script's input
# is its own parameters before any Go process exists, and script/test/opencode-pnpm-upgrade.sh's
# pre-Node guard case is what reddens when this line is deleted.
[ -z "${NODE_OPTIONS:-}${NODE_PATH:-}${BUN_OPTIONS:-}" ] || { echo 'manager runtime overrides are unsupported' >&2; exit 1; }
"$CONTRACT/recipe-contract" pnpm-environment "$DIR"
mkdir -p "$work/home" "$work/config" "$work/cache" "$work/data" "$work/state"
export HOME="$work/home" XDG_CONFIG_HOME="$work/config" XDG_CACHE_HOME="$work/cache" XDG_DATA_HOME="$work/data" XDG_STATE_HOME="$work/state"
[ "$(timeout --kill-after=5 20 pnpm --version --pm-on-fail=error --config.update-notifier=false)" = 11.11.0 ] || { echo 'pnpm 11.11.0 required' >&2; exit 1; }
version_arg="${1:-}"
version=$version_arg
if [ -z "$version" ]; then
    # Deliberately separate from the install reporter: view returns a document,
    # not the runner's NDJSON stream. Private state and a 60s bound still apply.
    # No RLIMIT_FSIZE: a packument is a file pnpm legitimately writes and may
    # exceed any small limit, which would abort a correct query with SIGXFSZ.
    (timeout --kill-after=5 60 pnpm view "$PACKAGE" dist-tags versions time \
        --config.update-notifier=false \
        --json --registry=https://registry.npmjs.org/) >"$work/registry.json"
    latest=$(jq -er '.["dist-tags"].latest | select(type == "string")' "$work/registry.json")
    version=$(select_cooldown_version "$PACKAGE" "$latest" "$(cat "$work/registry.json")")
fi
echo "==> pinning ${PACKAGE}: ${current} -> ${version}"

mkdir -p "$work/plugins"
cp "$DIR/package.json" "$work/plugins/package.json"
cp "$DIR/pnpm-lock.yaml" "$work/plugins/pnpm-lock.yaml"
cp "$DIR/pnpm-workspace.yaml" "$work/plugins/pnpm-workspace.yaml"
cp "$DIR/pnpm-inputs.sha256" "$work/plugins/pnpm-inputs.sha256"
cp "$REPO_ROOT/images/standard/Dockerfile" "$work/Dockerfile"

echo "==> updating pnpm-lock.yaml"
AGENT_VM_CONTRACT_DIR="$CONTRACT" AGENT_VM_FIXTURE_ROOT="$work" sh "$DIR/prepare-lock.sh" "$work/plugins" "$version" --refresh-lock

staged=$(jq -r --arg p "$PACKAGE" '.dependencies[$p]' "$work/plugins/package.json")
[ "$staged" = "$version" ] || {
    echo "error: staged manifest pins ${staged}, expected ${version}" >&2
    exit 1
}

set_version_label "$work/Dockerfile" opencode-claude AGENT_VERSION_OPENCODE_CLAUDE "$version"
grep -Fq "org.agent-vm.version.opencode-claude=\"\${AGENT_VERSION_OPENCODE_CLAUDE:-${version}}\"" "$work/Dockerfile" || {
    echo "error: the staged Dockerfile plugins label does not mirror ${version}" >&2
    exit 1
}

cat >"$work/report.txt" <<EOF
Pinned ${PACKAGE}@${version}; review manifest, lock, workspace, pins and Dockerfile.
EOF
# exec, not a child call: the publisher then owns every window from the first backup to
# its exit, including the ones between a child's return and the decision. Before #262
# this script had no signal handling at all and its EXIT trap deleted the backups a
# half-published tree needs, so a TERM left a half-published tree with nothing to
# restore from; the exec deletes that window rather than reporting it.
owner_token=$(hand_over_scratch "$work") || {
    echo 'cannot record the scratch handover' >&2
    exit 1
}
exec "$AVM_PIN" publish --root "$REPO_ROOT" --owner "$work" \
    --owner-token "$owner_token" --report "$work/report.txt" \
    "$work/plugins/package.json" "$DIR/package.json" \
    "$work/plugins/pnpm-lock.yaml" "$DIR/pnpm-lock.yaml" \
    "$work/plugins/pnpm-workspace.yaml" "$DIR/pnpm-workspace.yaml" \
    "$work/plugins/pnpm-inputs.sha256" "$DIR/pnpm-inputs.sha256" \
    "$work/Dockerfile" "$REPO_ROOT/images/standard/Dockerfile"
