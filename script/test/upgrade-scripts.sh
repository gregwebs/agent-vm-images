#!/usr/bin/env bash
# Black-box tests for the tool-layer upgrade scripts that remain
# (images/tools/pi/upgrade-pi.sh, images/tools/pi/bridge/upgrade-bridge.sh,
# images/tools/pi/antigravity/upgrade-antigravity.sh) and the shared resolver they
# source (script/build/npm-pin.sh).
#
# No registry and no network: a fake `npm` first on PATH answers `view` from a
# small fixture registry and, for `install --package-lock-only`, rewrites the
# lock in the working directory with a configurable jq filter. So the REAL
# scripts run end to end -- argument parsing, resolution, the scratch dir, and
# the copy-back -- against fixtures, and every failure policy (unpublished
# version, query failure, refused layout, unchanged files on failure) is
# exercised hermetically. `jq` is the real one.
#
# Several assertions grep for literal `${...}` LABEL patterns; the single quotes
# are deliberate, so disable SC2016 for the whole file.
# shellcheck disable=SC2016

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/upgrade-scripts-test.XXXXXX")"
TEST_ROOT="$(cd "$TEST_ROOT" && pwd -P)"
trap 'rm -rf "$TEST_ROOT"' EXIT

REAL_JQ="$(command -v jq || true)"
[[ -n "$REAL_JQ" ]] || { echo "FAIL: jq is required" >&2; exit 1; }
JQ_DIR="$(dirname "$REAL_JQ")"
# The Pi/bridge upgrades require node; keep it reachable from the fixture PATH.
NODE_DIR="$(dirname "$(command -v node)")"
# The four reviewed pnpm inputs every migrated upgrade publishes.
MIGRATED_INPUTS=(package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256)
# The upgrade fixture must exercise the same bytes the image would ship, so it
# reads the committed four inputs and refuses an incomplete set.
reviewed_dir() { # $1 committed dir
    local committed="$1" file
    for file in "${MIGRATED_INPUTS[@]}"; do
        [ -f "$REPO_ROOT/$committed/$file" ] || {
            echo "the committed $committed project is missing $file" >&2
            return 1
        }
    done
    printf '%s' "$REPO_ROOT/$committed"
}

# The scripts under test are bash-only; run them under the same bash as this
# test, so `bash script/test/upgrade-scripts.sh` and `/bin/bash ...` each cover
# their own interpreter (bash 3.2 on macOS).
BASH_BIN="${BASH:-/bin/bash}"

# The committed pins the fixture registry resolves to, so a re-pin is a no-op.
PI_PIN="$(jq -r '.dependencies["@earendil-works/pi-coding-agent"]' "$REPO_ROOT/images/tools/pi/package.json")"
PNPM_PIN="$(jq -r .version "$REPO_ROOT/images/pnpm/pin.json")"
BRIDGE_PIN="$(jq -r '.dependencies["pi-claude-bridge"]' "$REPO_ROOT/images/tools/pi/bridge/package.json")"
PNPM_BUMP=12.0.0

STUB_BIN="$TEST_ROOT/bin"
mkdir -p "$STUB_BIN"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

assert_contains() {
    [[ "$1" == *"$2"* ]] || fail "expected output to contain: $2 (got: $1)"
}

assert_not_contains() {
    [[ "$1" != *"$2"* ]] || fail "expected output NOT to contain: $2 (got: $1)"
}

assert_status_ok() {
    [[ $RUN_STATUS -eq 0 ]] || fail "expected success, got $RUN_STATUS: $RUN_OUTPUT"
}

assert_status_fail() {
    [[ $RUN_STATUS -ne 0 ]] || fail "expected failure, got success: $RUN_OUTPUT"
}

assert_label() { # $1 file, $2 exact literal
    grep -Fq "$2" "$1" || fail "expected $1 to contain the label: $2"
}

# The fake `npm`. `view` answers only the two forms the scripts under test
# issue -- `view PKG dist-tags versions time --json` (the cooldown-aware
# resolver) and `view PKG@VERSION dist.integrity` (upgrade-pi.sh's sibling refill) -- from
# $STUB_REGISTRY (a JSON fixture); an unknown package or version is npm's E404
# (exit 1), STUB_VIEW_FAIL models an unreachable registry, and any *other* view
# form fails loudly so a test cannot pass against an unmodelled query. `install`
# copies $STUB_SEED_LOCK into the cwd when no lock is present (pi regenerates
# from nothing) and applies $STUB_INSTALL_JQ, modelling what the registry would
# produce.
cat >"$STUB_BIN/npm" <<'SH'
#!/usr/bin/env bash
set -euo pipefail

printf '%s\n' "$*" >>"${STUB_LOG:-/dev/null}"

npm_404() {
    echo "npm error code E404" >&2
    echo "npm error 404 Not Found - GET https://registry.npmjs.org/$1 - Not found" >&2
    echo "npm error 404  '$1@*' is not in this registry." >&2
    exit 1
}

case "${1:-}" in
    view)
        shift
        if [ "${STUB_VIEW_FAIL:-}" = 1 ]; then
            echo "npm error network request to the registry failed" >&2
            exit 1
        fi
        if [ "${2:-}" = dist-tags ] && [ "${3:-}" = versions ] && [ "${4:-}" = time ] && [ "${5:-}" = --json ]; then
            pkg=$1
            jq -e --arg p "$pkg" '.packages[$p]' "$STUB_REGISTRY" >/dev/null || npm_404 "$pkg"
            jq -c --arg p "$pkg" \
                '{ "dist-tags": .packages[$p]["dist-tags"], versions: .packages[$p].versions, time: .packages[$p].time }' \
                "$STUB_REGISTRY"
        elif [ "${2:-}" = dist.integrity ]; then
            spec=$1
            pkg=${spec%@*}
            ver=${spec##*@}
            jq -e --arg p "$pkg" '.packages[$p]' "$STUB_REGISTRY" >/dev/null || npm_404 "$pkg"
            jq -e --arg p "$pkg" --arg v "$ver" \
                '(.packages[$p].versions // []) | index($v)' "$STUB_REGISTRY" >/dev/null \
                || npm_404 "${pkg}@${ver}"
            jq -r --arg p "$pkg" --arg v "$ver" '.packages[$p].integrity[$v] // empty' "$STUB_REGISTRY"
        else
            echo "stub npm: unhandled view form: $*" >&2
            exit 3
        fi
        ;;
    install)
        if [ -n "${STUB_SEED_LOCK:-}" ] && [ ! -f package-lock.json ]; then
            cp "$STUB_SEED_LOCK" package-lock.json
        fi
        [ -f package-lock.json ] || {
            echo "stub npm: no package-lock.json to update" >&2
            exit 4
        }
        jq "${STUB_INSTALL_JQ:-.}" package-lock.json >package-lock.json.tmp
        mv package-lock.json.tmp package-lock.json
        ;;
    *)
        echo "stub npm: unhandled invocation: $*" >&2
        exit 5
        ;;
esac
SH
chmod +x "$STUB_BIN/npm"

# The publication is Go (#262): every upgrade ends in `exec avm-pin publish`, so the
# real owner is what these cases drive. The fixture checkout has no cmd/avm-pin, so
# `script/build/avm-pin.sh` takes the binary PATH names -- this one, built once with
# the suite-only seam grammar. The seams (a pause at a named window, a refused write
# and a refused restore) are compiled into that build alone; the shipped build has no
# grammar for them.
AVM_PIN_FIXTURE=$(bash "$REPO_ROOT/script/build/avm-pin.sh" --fixture) ||
    { echo 'FAIL: cannot build the fixture avm-pin writer' >&2; exit 1; }
cp -p "$AVM_PIN_FIXTURE" "$STUB_BIN/avm-pin"
chmod +x "$STUB_BIN/avm-pin"

CASE=""

new_case() {
    unset STUB_VIEW_FAIL STUB_SEED_LOCK STUB_INSTALL_JQ PI_INTEGRITY AVM_PIN_FIXTURE_SEAMS
    CASE="$TEST_ROOT/$1"
    CAPTURE=$CASE/capture
    rm -rf "$CAPTURE"
    mkdir -p "$CASE/home" "$CASE/script/build" "$CASE/images/tools/pi/bridge" \
        "$CASE/images/tools/pi/antigravity" \
        "$CASE/expected/pi" "$CASE/expected/bridge" \
        "$CASE/expected/antigravity"
    cp "$REPO_ROOT/script/build/npm-pin.sh" "$CASE/script/build/"
    cp "$REPO_ROOT/script/build/dockerfile-label.sh" "$CASE/script/build/"
    # The locator, not the shell engine: the upgrades no longer source the engine.
    cp "$REPO_ROOT/script/build/avm-pin.sh" "$CASE/script/build/"
    cp "$REPO_ROOT/script/build/publication-handover.sh" "$CASE/script/build/"
    cp "$REPO_ROOT/images/tools/pnpm-project.py" "$REPO_ROOT/images/tools/pnpm-host-manager.py" \
        "$CASE/images/tools/"
    cp "$REPO_ROOT/images/tools/pi/upgrade-pi.sh" "$REPO_ROOT/images/tools/pi/prepare-lock.sh" \
        "$CASE/images/tools/pi/"
    cp "$REPO_ROOT/images/tools/pi/bridge/upgrade-bridge.sh" \
        "$REPO_ROOT/images/tools/pi/bridge/prepare-lock.sh" \
        "$CASE/images/tools/pi/bridge/"
    cp "$REPO_ROOT/images/tools/pi/antigravity/upgrade-antigravity.sh" \
        "$REPO_ROOT/images/tools/pi/antigravity/prepare-lock.sh" \
        "$CASE/images/tools/pi/antigravity/"
    local pi_dir bridge_dir antigravity_dir
    pi_dir="$(reviewed_dir images/tools/pi)"
    bridge_dir="$(reviewed_dir images/tools/pi/bridge)"
    antigravity_dir="$(reviewed_dir images/tools/pi/antigravity)"
    for name in "${MIGRATED_INPUTS[@]}"; do
        cp "$pi_dir/$name" "$CASE/images/tools/pi/$name"
        cp "$bridge_dir/$name" "$CASE/images/tools/pi/bridge/$name"
        cp "$antigravity_dir/$name" "$CASE/images/tools/pi/antigravity/$name"
    done
    mkdir -p "$CASE/images/standard" "$CASE/images/pnpm"
    cp "$REPO_ROOT/images/pnpm/pin.json" "$CASE/images/pnpm/pin.json"
    cp "$REPO_ROOT/images/standard/Dockerfile" "$CASE/images/standard/Dockerfile"
    # Pristine snapshots: a failed run must leave the live files byte-identical.
    for name in "${MIGRATED_INPUTS[@]}"; do
        cp "$CASE/images/tools/pi/$name" "$CASE/expected/pi/$name"
        cp "$CASE/images/tools/pi/bridge/$name" "$CASE/expected/bridge/$name"
        cp "$CASE/images/tools/pi/antigravity/$name" "$CASE/expected/antigravity/$name"
    done
    # Dockerfile snapshots: the LABEL mirrors must not change on a failed run
    # either, and the bridge bump edits the PARENT pi Dockerfile.
    cp "$CASE/images/standard/Dockerfile" "$CASE/expected/pi/Dockerfile"
    cp "$CASE/images/standard/Dockerfile" "$CASE/expected/bridge/Dockerfile"
    cp "$CASE/images/standard/Dockerfile" "$CASE/expected/antigravity/Dockerfile"
    # The staged prefixes live outside the fixture checkout, so the composed
    # helper must be the checkout's own `images/recipe-contract` directory: that
    # is the authorized shape for an upgrade whose scratch tree is a canonical
    # child of the checkout it came from.
    mkdir -p "$CASE/images/recipe-contract"
    cp -p "$COMPOSED_CONTRACT/recipe-contract" "$CASE/images/recipe-contract/"
    : >"$CASE/npm.log"
    write_registry
}

# The fixture registry, defaulting to the committed pins. Only tag discovery is
# left: the Pi/bridge upgrades take every archive identity and SRI from the pnpm
# graph, so there is no npm `view … dist.integrity` refill to model.
# Every fixture version is published long before the cooldown cutoff, so the
# default `latest` resolution selects the tag itself. A case that needs a fresh
# release passes its own timestamp to registry_add_version.
OLD_PUBLISH='2020-01-01T00:00:00.000Z'

write_registry() {
    jq -n \
        --arg pi "$PI_PIN" --arg pnpm "$PNPM_PIN" \
        --arg pnb "$PNPM_BUMP" --arg bridge "$BRIDGE_PIN" --arg old "$OLD_PUBLISH" '
        {
          packages: {
            "@earendil-works/pi-coding-agent": {"dist-tags": {latest: $pi, next: $pi}, "versions": [$pi], "time": {($pi): $old}},
            "pnpm": {"dist-tags": {latest: $pnpm, next: $pnpm}, "versions": [$pnpm, $pnb], "time": {($pnpm): $old, ($pnb): $old}},
            "pi-claude-bridge": {"dist-tags": {latest: $bridge, next: $bridge}, "versions": [$bridge], "time": {($bridge): $old}}

          }
        }' >"$CASE/registry.json"
}

# Add a publishable version for PACKAGE, optionally pointing dist-tag TAG at it,
# with an optional publish timestamp (OLD_PUBLISH by default).
registry_add_version() {
    local pkg="$1" ver="$2" tag="${3:-}" when="${4:-$OLD_PUBLISH}"
    if [ -n "$tag" ]; then
        jq --arg p "$pkg" --arg v "$ver" --arg t "$tag" --arg when "$when" \
            '.packages[$p].versions += [$v] | .packages[$p].time[$v] = $when | .packages[$p]["dist-tags"][$t] = $v' \
            "$CASE/registry.json" >"$CASE/registry.json.tmp"
    else
        jq --arg p "$pkg" --arg v "$ver" --arg when "$when" \
            '.packages[$p].versions += [$v] | .packages[$p].time[$v] = $when' \
            "$CASE/registry.json" >"$CASE/registry.json.tmp"
    fi
    mv "$CASE/registry.json.tmp" "$CASE/registry.json"
}

run_upgrade() {
    local script="$1"
    shift
    set +e
    RUN_OUTPUT="$(env -i \
        "PATH=$STUB_BIN:$JQ_DIR:$NODE_DIR:/usr/bin:/bin:/usr/sbin:/sbin" \
        "HOME=$CASE/home" \
        "TMPDIR=$CASE" \
        "AGENT_VM_CONTRACT_DIR=$CASE/images/recipe-contract" \
        "AGENT_VM_FIXTURE_PNPM=${AGENT_VM_FIXTURE_PNPM:-}" \
        "STUB_REGISTRY=$CASE/registry.json" \
        "STUB_LOG=$CASE/npm.log" \
        "STUB_VIEW_FAIL=${STUB_VIEW_FAIL:-}" \
        "STUB_SEED_LOCK=${STUB_SEED_LOCK:-}" \
        "STUB_INSTALL_JQ=${STUB_INSTALL_JQ:-.}" \
        "AVM_PIN_FIXTURE_SEAMS=${AVM_PIN_FIXTURE_SEAMS:-}" \
        "AVM_PIN_FIXTURE_CAPTURE=$CAPTURE" \
        "$BASH_BIN" "$script" "$@" 2>&1)"
    RUN_STATUS=$?
    set -e
}

# run_upgrade_signalled runs one upgrade until the fixture seam pauses at the window
# the seam list names, then delivers TERM. The pause is released by that signal, not
# by a timer, so the row cannot pass by racing a sleep.
run_upgrade_signalled() {
    local script="$1" log="$CASE/signal.log"
    shift
    : >"$log"
    set +e
    env -i \
        "PATH=$STUB_BIN:$JQ_DIR:$NODE_DIR:/usr/bin:/bin:/usr/sbin:/sbin" \
        "HOME=$CASE/home" \
        "TMPDIR=$CASE" \
        "AGENT_VM_CONTRACT_DIR=$CASE/images/recipe-contract" \
        "AGENT_VM_FIXTURE_PNPM=${AGENT_VM_FIXTURE_PNPM:-}" \
        "STUB_REGISTRY=$CASE/registry.json" \
        "STUB_LOG=$CASE/npm.log" \
        "STUB_VIEW_FAIL=${STUB_VIEW_FAIL:-}" \
        "STUB_SEED_LOCK=${STUB_SEED_LOCK:-}" \
        "STUB_INSTALL_JQ=${STUB_INSTALL_JQ:-.}" \
        "AVM_PIN_FIXTURE_SEAMS=$AVM_PIN_FIXTURE_SEAMS" \
        "AVM_PIN_FIXTURE_CAPTURE=$CAPTURE" \
        "$BASH_BIN" "$script" "$@" >"$log" 2>&1 &
    local pid=$! waited=0
    while [ "$waited" -lt 900 ]; do
        grep -Fq 'avm-pin-fixture: paused at ' "$log" 2>/dev/null && break
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.1
        waited=$((waited + 1))
    done
    kill -TERM "$pid" 2>/dev/null
    wait "$pid"
    RUN_STATUS=$?
    set -e
    RUN_OUTPUT=$(cat "$log")
    grep -Fq 'avm-pin-fixture: paused at ' "$log" ||
        fail "the seam never paused: $RUN_OUTPUT"
}

# project_dir WHICH: the directory one provider's four inputs live in.
project_dir() {
    case "$1" in
        pi) printf 'images/tools/pi' ;;
        bridge) printf 'images/tools/pi/bridge' ;;
        antigravity) printf 'images/tools/pi/antigravity' ;;
        *) fail "unknown project $1" ;;
    esac
}

assert_files_unchanged() {
    local which="$1" base exp dockerfile
    base=$(project_dir "$which")
    dockerfile="$CASE/images/standard/Dockerfile"
    for exp in "${MIGRATED_INPUTS[@]}"; do
        cmp -s "$CASE/expected/$which/$exp" "$CASE/$base/$exp" \
            || fail "$which/$exp changed (expected byte-identical)"
    done
    cmp -s "$CASE/expected/$which/Dockerfile" "$dockerfile" \
        || fail "$which Dockerfile changed (expected byte-identical)"
}

# --- pi/bridge: four-input publication, partial failure, absent pre-image ----
#
# The upgrades publish FOUR pnpm inputs plus one central Dockerfile LABEL in one
# transaction. Resolution itself belongs to the owning preparation driver and is
# proved by script/test/pi-prepare-project.py against a recorded manager; what
# these cases own is the publication half, so the fixture binds a driver that
# stages the reviewed four inputs at the requested version (keeping every archive
# SRI) while the REAL composed `recipe-contract` still gates the result with
# `pnpm-lock check` and `pnpm-lock graph`.

# The fixture driver. It is deliberately a version-only re-pin: the graph's
# identities, SRI, peers and edges stay the reviewed bytes, which is exactly the
# shape the publication transaction must carry through unchanged.
fixture_prepare() { # $1 case dir
    cat >"$1/images/tools/pi/prepare-lock.sh" <<'SH'
#!/bin/sh
# Fixture-only preparation: stage the reviewed inputs at the requested exact
# version. No manager, no network, no resolution.
set -eu
prefix=$1 version=$2
shift 2
[ "${1:-}" = --refresh-lock ] || exit 2
[ -f "$prefix/package.json" ] || exit 1
name=$(jq -r '.dependencies | keys[0]' "$prefix/package.json")
old=$(jq -r --arg n "$name" '.dependencies[$n]' "$prefix/package.json")
[ "$old" != "$version" ] || exit 1
sed -e "s|^        specifier: $old\$|        specifier: $version|" \
    -e "s|^        version: $old|        version: $version|" \
    -e "s|^  '$name@$old|  '$name@$version|" \
    -e "s|^  $name@$old|  $name@$version|" \
    "$prefix/pnpm-lock.yaml" >"$prefix/pnpm-lock.yaml.tmp" || exit 1
mv "$prefix/pnpm-lock.yaml.tmp" "$prefix/pnpm-lock.yaml"
jq --arg n "$name" --arg v "$version" '.dependencies[$n] = $v' "$prefix/package.json" \
    >"$prefix/package.json.tmp" || exit 1
mv "$prefix/package.json.tmp" "$prefix/package.json"
(cd "$prefix" && sha256sum package.json pnpm-lock.yaml pnpm-workspace.yaml >pnpm-inputs.sha256)
SH
    chmod +x "$1/images/tools/pi/prepare-lock.sh"
    cp "$1/images/tools/pi/prepare-lock.sh" "$1/images/tools/pi/bridge/prepare-lock.sh"
    cp "$1/images/tools/pi/prepare-lock.sh" "$1/images/tools/pi/antigravity/prepare-lock.sh"
    chmod +x "$1/images/tools/pi/bridge/prepare-lock.sh" \
        "$1/images/tools/pi/antigravity/prepare-lock.sh"
}

# assert_published WHICH VERSION: the four live inputs are the staged bytes (the
# pin file agrees with them), the project's label mirrors VERSION, and the other
# project's inputs and label are untouched.
assert_published() { # $1 which, $2 version
    local which="$1" version="$2" base target label_arg pinned other
    base=$(project_dir "$which")
    case "$which" in
        pi) target=pi; label_arg=AGENT_VERSION_PI
            pinned=@earendil-works/pi-coding-agent ;;
        bridge) target=pi-claude-bridge
            label_arg=AGENT_VERSION_PI_CLAUDE_BRIDGE
            pinned=pi-claude-bridge ;;
        antigravity) target=pi-antigravity
            label_arg=AGENT_VERSION_PI_ANTIGRAVITY
            pinned=pi-antigravity ;;
    esac
    [ "$(jq -r --arg n "$pinned" '.dependencies[$n]' "$CASE/$base/package.json")" = "$version" ] ||
        fail "$which package.json was not published at $version"
    (cd "$CASE/$base" && sha256sum -c pnpm-inputs.sha256 >/dev/null) ||
        fail "$which pnpm-inputs.sha256 does not describe the published inputs"
    grep -Fq "org.agent-vm.version.$target=\"\${$label_arg:-$version}\"" \
        "$CASE/images/standard/Dockerfile" || fail "$which label was not published at $version"
    for other in pi bridge antigravity; do
        [ "$other" = "$which" ] && continue
        for file in "${MIGRATED_INPUTS[@]}"; do
            cmp -s "$CASE/expected/$other/$file" "$CASE/$(project_dir "$other")/$file" ||
                fail "the $other project changed while $which was published"
        done
    done
}

# The composed helper is the real gate for the staged graph, so the native build
# is resolved once and copied into each fixture checkout.
COMPOSED_CONTRACT="${RECIPE_CONTRACT_CONTEXT:-$(bash "$REPO_ROOT/script/build/recipe-contract.sh" --native)}/out"
[ -x "$COMPOSED_CONTRACT/recipe-contract" ] ||
    { echo 'FAIL: no composed recipe-contract helper' >&2; exit 1; }
export AGENT_VM_FIXTURE_PNPM=1

# --- every provider publishes, fails, is interrupted and is refused -------------
#
# The five publication destinations are package.json, pnpm-lock.yaml,
# pnpm-workspace.yaml, pnpm-inputs.sha256 and the central Dockerfile, in that order.
# The fixture seams name a destination by that index; the retained layout the owner
# prints is <work>/backup/N and the owner's own scratch.
#
# The rows are counted, and the floor is the count: pi, the bridge and the antigravity
# provider each have a success, a restored failure, a status 3, a mid-copy signal and a
# backup-phase signal (15), pi and the bridge keep the row that refuses a missing committed
# input (17), and pi has the row that verifies the scratch removal (18). A floor below the
# count is a floor a row can walk out of, and a suite that quietly stopped publishing would
# otherwise pass on the rows it had left.
PUBLICATION_ROWS=0
publication_row() { PUBLICATION_ROWS=$((PUBLICATION_ROWS + 1)); }
PUBLICATION_ROWS_FLOOR=18

DESTINATION_NAMES=(package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256 Dockerfile)

# mode_of PATH: the permission bits, so a row can hold a published file to the mode its
# pre-image had instead of to whatever the copy happened to leave.
mode_of() {
    if stat -c '%a' "$1" >/dev/null 2>&1; then
        stat -c '%a' "$1"
    else
        stat -f '%Lp' "$1"
    fi
}

# write_modes FILE PATH...: one `MODE PATH` line per path, for a later comparison.
write_modes() {
    local out=$1 dest
    shift
    : >"$out"
    for dest in "$@"; do
        printf '%s %s\n' "$(mode_of "$dest")" "$dest" >>"$out"
    done
}

# capture_count: the destinations the publisher was actually handed. A capture that is
# empty would make every byte comparison below vacuous, so its size is a floor.
capture_count() {
    local count=0
    while [ -f "$CAPTURE/staged/$count" ]; do count=$((count + 1)); done
    printf '%s' "$count"
}

capture_floor() { # $1 which
    local count index
    count=$(capture_count)
    [ "$count" -eq 5 ] ||
        fail "$1: the publisher was handed $count destinations, want 5 (capture $CAPTURE)"
    # A floor over file names is not a floor over content: five empty files would satisfy
    # the count and make every comparison below vacuous.
    for index in 0 1 2 3 4; do
        [ -s "$CAPTURE/staged/$index" ] ||
            fail "$1: the captured destination $index is empty"
    done
}

# assert_staged_published WHICH PROJECT: every live file is byte-identical to the file
# the publisher was handed, not merely a self-consistent set naming the new version.
assert_staged_published() { # $1 which, $2 project dir
    local which="$1" base="$2" index=0 name
    capture_floor "$which"
    for name in package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256; do
        cmp -s "$CAPTURE/staged/$index" "$CASE/$base/$name" ||
            fail "$which: $name is not the bytes the publisher was handed"
        index=$((index + 1))
    done
    cmp -s "$CAPTURE/staged/$index" "$CASE/images/standard/Dockerfile" ||
        fail "$which: the Dockerfile is not the bytes the publisher was handed"
}

# assert_copies WHICH KIND EXPECTED: the destination indices the publisher's own copy
# hook recorded, in order. EXPECTED ends with a space, as the rendered sequence does.
assert_copies() { # $1 which, $2 kind, $3 expected
    local which="$1" kind="$2" expected="$3" actual
    [ -f "$CAPTURE/copies.log" ] ||
        fail "$which: no copy log; the capture is empty (capture $CAPTURE)"
    actual=$(sed -n "s/^$kind //p" "$CAPTURE/copies.log" | tr '\n' ' ')
    [ "$actual" = "$expected" ] || fail "$which: $kind was [$actual], want [$expected]"
}

# retained_path OUTPUT LABEL: the absolute path the owner printed after LABEL.
retained_path() {
    printf '%s\n' "$1" | sed -n "s|^$2 ||p" | head -n 1
}

# assert_retained_publication WHICH STAGED: the owner printed both directories, the
# complete backup set is the pre-publication bytes, and the staged inputs are still in
# the owner's scratch. STAGED names the staged subdirectory.
assert_retained_publication() { # $1 which, $2 staged relative path
    local which="$1" staged="$2" work owner index
    work=$(retained_path "$RUN_OUTPUT" 'recovery material retained at')
    owner=$(retained_path "$RUN_OUTPUT" 'owner scratch retained at')
    [ -n "$work" ] && [ -d "$work" ] ||
        fail "$which: no retained publication directory: $RUN_OUTPUT"
    [ -n "$owner" ] && [ -d "$owner" ] ||
        fail "$which: no retained owner scratch: $RUN_OUTPUT"
    # Every artefact the outcome names must exist as a regular file before it is
    # compared: an absent file is not evidence that a backup was retained.
    [ -f "$work/backup/.complete" ] && [ ! -L "$work/backup/.complete" ] ||
        fail "$which: the retained backups are not complete"
    RETAINED_WORK=$work
    for index in 0 1 2 3 4; do
        [ -f "$work/backup/$index" ] && [ ! -L "$work/backup/$index" ] ||
            fail "$which: retained backup $index is missing or not a regular file"
        cmp -s "$work/backup/$index" "$CASE/expected/$which/${DESTINATION_NAMES[$index]}" ||
            fail "$which: retained backup $index is not the pre-publication bytes"
    done
    [ -f "$owner/$staged/pnpm-workspace.yaml" ] ||
        fail "$which: the owner scratch does not hold the staged inputs"
}

# assert_recovery_record WHICH: an undecided outcome carries a readable record of what it
# was doing. A mid-copy signal retains the backups without one, because nothing was left
# undecided — the sources were restored.
assert_recovery_record() { # $1 which
    [ -n "${RETAINED_WORK:-}" ] && [ -f "$RETAINED_WORK/recovery.json" ] &&
        [ ! -L "$RETAINED_WORK/recovery.json" ] ||
        fail "$1: the retained directory holds no recovery record: ${RETAINED_WORK:-none}"
    jq -e . "$RETAINED_WORK/recovery.json" >/dev/null ||
        fail "$1: the recovery record is not JSON"
}

# assert_nothing_retained WHICH: no recovery material and no leftover scratch. R1
# (ruled on #213) is the backup-phase window: 128+N, sources unchanged, nothing
# retained. The shell engine said 3 here; the owner's ruling is the declared limit.
assert_nothing_retained() { # $1 which
    local which="$1"
    [ -z "$(retained_path "$RUN_OUTPUT" 'recovery material retained at')" ] ||
        fail "$which: the backup phase retained recovery material"
    [ -z "$(retained_path "$RUN_OUTPUT" 'owner scratch retained at')" ] ||
        fail "$which: the backup phase retained the owner scratch"
    # Both directories: the caller's scratch and the publisher's own work directory.
    [ -z "$(find "$CASE" -maxdepth 1 -name "$which-upgrade.*" -type d -print -quit)" ] ||
        fail "$which: the backup phase left its scratch behind"
    [ -z "$(find "$CASE" -maxdepth 1 -name 'pin-publish.*' -type d -print -quit)" ] ||
        fail "$which: the backup phase left the publisher's work directory behind"
}

# publication_rows WHICH SCRIPT PACKAGE VERSION STAGED
publication_rows() {
    local which="$1" script="$2" package="$3" version="$4" staged="$5" base lock
    base=$(project_dir "$which")

    new_case "$which-upgrade-publishes-four-inputs"
    fixture_prepare "$CASE"
    registry_add_version "$package" "$version"
    write_modes "$CASE/modes.before" "$CASE/$base/package.json" \
        "$CASE/$base/pnpm-lock.yaml" "$CASE/$base/pnpm-workspace.yaml" \
        "$CASE/$base/pnpm-inputs.sha256" "$CASE/images/standard/Dockerfile"
    run_upgrade "$CASE/$script" "$version"
    assert_status_ok
    assert_published "$which" "$version"
    # The subject of a publication row is the staged bytes and the mode each destination
    # already had, not a self-consistent set that could be wrong everywhere at once.
    assert_staged_published "$which" "$base"
    write_modes "$CASE/modes.after" "$CASE/$base/package.json" \
        "$CASE/$base/pnpm-lock.yaml" "$CASE/$base/pnpm-workspace.yaml" \
        "$CASE/$base/pnpm-inputs.sha256" "$CASE/images/standard/Dockerfile"
    cmp -s "$CASE/modes.before" "$CASE/modes.after" ||
        fail "$which: a published destination changed mode"
    # The report is the owner's: it is printed only after a decided 0.
    assert_contains "$RUN_OUTPUT" "==> pinned $package@$version"
    publication_row

    # A refused write restores every destination it touched and discards the
    # invocation's own scratch: the owner's status 1.
    new_case "$which-upgrade-restored-failure"
    fixture_prepare "$CASE"
    registry_add_version "$package" "$version"
    AVM_PIN_FIXTURE_SEAMS=fail-write=2
    run_upgrade "$CASE/$script" "$version"
    [ "$RUN_STATUS" -eq 1 ] || fail "$which: a refused write must exit 1 (got $RUN_STATUS): $RUN_OUTPUT"
    assert_contains "$RUN_OUTPUT" "publication failed ("
    assert_not_contains "$RUN_OUTPUT" "recovery material retained at"
    assert_not_contains "$RUN_OUTPUT" "==> pinned"
    assert_files_unchanged "$which"
    # The inclusive walk is the publisher's own record: three publishes were attempted
    # and every touched destination was restored in reverse, including the one whose
    # write failed.
    assert_copies "$which" publish "0 1 2 "
    assert_copies "$which" restore "2 1 0 "
    publication_row

    # A restore that cannot put one destination back is status 3: the material is
    # retained, printed and authoritative.
    new_case "$which-upgrade-rollback-incomplete"
    fixture_prepare "$CASE"
    registry_add_version "$package" "$version"
    AVM_PIN_FIXTURE_SEAMS=fail-write=2,fail-restore=1
    run_upgrade "$CASE/$script" "$version"
    [ "$RUN_STATUS" -eq 3 ] || fail "$which: an incomplete rollback must exit 3 (got $RUN_STATUS): $RUN_OUTPUT"
    assert_contains "$RUN_OUTPUT" "restore incomplete ("
    assert_not_contains "$RUN_OUTPUT" "==> pinned"
    assert_retained_publication "$which" "$staged"
    assert_recovery_record "$which"
    # The walk continues past the refused restore, and only that destination keeps the
    # bytes the failed publication left there. Its existence is asserted first: a
    # missing file would make the comparison below fail for the wrong reason.
    assert_copies "$which" restore "2 1 0 "
    lock="$CASE/$(project_dir "$which")/pnpm-lock.yaml"
    [ -f "$lock" ] || fail "$which: the refused restore left no file at all"
    if cmp -s "$CASE/expected/$which/pnpm-lock.yaml" "$lock"; then
        fail "$which: the refused restore was ignored"
    fi
    for index in 0 2 3; do
        cmp -s "$CASE/expected/$which/${DESTINATION_NAMES[$index]}" \
            "$CASE/$(project_dir "$which")/${DESTINATION_NAMES[$index]}" ||
            fail "$which: destination $index was not restored"
    done
    publication_row

    # A TERM after destination 2 landed restores every destination and keeps the
    # complete backup set: no half-published sources, no deleted recovery.
    new_case "$which-upgrade-signal-during-publish"
    fixture_prepare "$CASE"
    registry_add_version "$package" "$version"
    AVM_PIN_FIXTURE_SEAMS=pause-at=publish:2
    run_upgrade_signalled "$CASE/$script" "$version"
    [ "$RUN_STATUS" -eq 143 ] || fail "$which: a TERM during publication must exit 143 (got $RUN_STATUS): $RUN_OUTPUT"
    assert_contains "$RUN_OUTPUT" "publication interrupted; sources restored"
    assert_not_contains "$RUN_OUTPUT" "==> pinned"
    assert_files_unchanged "$which"
    assert_retained_publication "$which" "$staged"
    assert_copies "$which" restore "2 1 0 "
    publication_row

    # A TERM while the backups are being taken writes nothing, so it restores nothing
    # and retains nothing: 128+N with the sources unchanged (R1 = A).
    new_case "$which-upgrade-signal-during-backup"
    fixture_prepare "$CASE"
    registry_add_version "$package" "$version"
    AVM_PIN_FIXTURE_SEAMS=pause-at=backup:0
    run_upgrade_signalled "$CASE/$script" "$version"
    [ "$RUN_STATUS" -eq 143 ] ||
        fail "$which: a TERM during the backup phase must exit 143 (got $RUN_STATUS): $RUN_OUTPUT"
    assert_contains "$RUN_OUTPUT" "interrupted before publication; sources unchanged"
    assert_not_contains "$RUN_OUTPUT" "==> pinned"
    assert_files_unchanged "$which"
    assert_nothing_retained "$which"
    publication_row
}

publication_rows pi images/tools/pi/upgrade-pi.sh @earendil-works/pi-coding-agent 1.4.1 pi
publication_rows bridge images/tools/pi/bridge/upgrade-bridge.sh pi-claude-bridge 0.8.1 bridge
publication_rows antigravity images/tools/pi/antigravity/upgrade-antigravity.sh pi-antigravity \
    1.0.1 antigravity

# A committed input that is absent stops the run while it stages, before anything is
# published: these five read every destination as a staging input, so an absent
# pre-image cannot reach the owner from here. The owner's own absent-destination
# rollback is witnessed where the transaction is
# (`internal/publication`: TestRollbackRemovesADestinationPublicationCreated); what this
# row owns is that a missing input is refused with nothing published, nothing retained
# and no scratch left behind.
for spec in "pi:images/tools/pi/upgrade-pi.sh:@earendil-works/pi-coding-agent:1.4.1" \
    "bridge:images/tools/pi/bridge/upgrade-bridge.sh:pi-claude-bridge:0.8.1"; do
    IFS=: read -r which script package version <<<"$spec"
    new_case "$which-upgrade-absent-input"
    fixture_prepare "$CASE"
    registry_add_version "$package" "$version"
    rm "$CASE/$(project_dir "$which")/pnpm-workspace.yaml"
    run_upgrade "$CASE/$script" "$version"
    [ "$RUN_STATUS" -eq 1 ] ||
        fail "$which: a missing committed input must exit 1 (got $RUN_STATUS): $RUN_OUTPUT"
    assert_contains "$RUN_OUTPUT" "No such file or directory"
    [ ! -f "$CAPTURE/copies.log" ] ||
        fail "$which: the missing input still reached the publication"
    for name in package.json pnpm-lock.yaml pnpm-inputs.sha256; do
        cmp -s "$CASE/expected/$which/$name" "$CASE/$(project_dir "$which")/$name" ||
            fail "$which: $name changed although nothing was published"
    done
    cmp -s "$CASE/expected/$which/Dockerfile" "$CASE/images/standard/Dockerfile" ||
        fail "$which: the Dockerfile changed although nothing was published"
    [ -z "$(find "$CASE" -maxdepth 1 \( -name "$which-upgrade.*" -o -name 'pin-publish.*' \) -print -quit)" ] ||
        fail "$which: a refused run left scratch behind"
    publication_row
done

# The removal of the caller's scratch is verified, not believed: the fixture seam makes the
# transaction's own removal report success while leaving the directory, and the shipped
# code must say so instead of a silent status 0.
new_case pi-upgrade-removal-is-verified
fixture_prepare "$CASE"
registry_add_version @earendil-works/pi-coding-agent 1.4.1
AVM_PIN_FIXTURE_SEAMS=keep-owner
run_upgrade "$CASE/images/tools/pi/upgrade-pi.sh" 1.4.1
assert_status_ok
assert_contains "$RUN_OUTPUT" "==> pinned @earendil-works/pi-coding-agent@1.4.1"
assert_contains "$RUN_OUTPUT" "owner scratch cleanup reported success, but "
assert_contains "$RUN_OUTPUT" " still exists"
# The line names a directory that really is still there, and the removal was not retried.
leftover=$(retained_path "$RUN_OUTPUT" "owner scratch cleanup reported success, but")
leftover=${leftover% still exists}
leftover=${leftover% }
[ -n "$leftover" ] && [ -d "$leftover" ] ||
    fail "pi: the verification named no surviving directory: $RUN_OUTPUT"
rm -rf "$leftover"
publication_row

[ "$PUBLICATION_ROWS" -ge "$PUBLICATION_ROWS_FLOOR" ] ||
    fail "the publication rows fell to $PUBLICATION_ROWS, below the reviewed floor of $PUBLICATION_ROWS_FLOOR"
echo "publication rows: $PUBLICATION_ROWS (floor $PUBLICATION_ROWS_FLOOR)"

# A failure at any one of the five destinations restores every destination --
# including the one whose write had already truncated -- and leaves the checkout
# byte-identical.
new_case pi-upgrade-partial-publish-restores
fixture_prepare "$CASE"
registry_add_version @earendil-works/pi-coding-agent 1.4.1
for index in 0 1 2 3 4; do
    AVM_PIN_FIXTURE_SEAMS="fail-write=$index"
    run_upgrade "$CASE/images/tools/pi/upgrade-pi.sh" 1.4.1
    assert_status_fail
    assert_contains "$RUN_OUTPUT" "publication failed ("
    assert_files_unchanged pi
    assert_copies pi restore "$(seq "$index" -1 0 | tr '\n' ' ')"
done

new_case pi-upgrade-refuses-npm-model
fixture_prepare "$CASE"
jq 'del(.packageManager)' "$CASE/images/tools/pi/package.json" >"$CASE/images/tools/pi/package.json.tmp"
mv "$CASE/images/tools/pi/package.json.tmp" "$CASE/images/tools/pi/package.json"
run_upgrade "$CASE/images/tools/pi/upgrade-pi.sh"
assert_status_fail
assert_contains "$RUN_OUTPUT" "packageManager disagrees with the reviewed base pin"

new_case bridge-upgrade-refuses-npm-model
fixture_prepare "$CASE"
jq 'del(.packageManager)' "$CASE/images/tools/pi/bridge/package.json" \
    >"$CASE/images/tools/pi/bridge/package.json.tmp"
mv "$CASE/images/tools/pi/bridge/package.json.tmp" "$CASE/images/tools/pi/bridge/package.json"
run_upgrade "$CASE/images/tools/pi/bridge/upgrade-bridge.sh"
assert_status_fail
assert_contains "$RUN_OUTPUT" "packageManager disagrees with the reviewed base pin"

new_case pi-upgrade-ci-refusal
set +e
RUN_OUTPUT="$(env -i "PATH=$STUB_BIN:/usr/bin:/bin" "HOME=$CASE/home" "TMPDIR=$CASE" \
    "GITHUB_ACTIONS=true" "$BASH_BIN" "$CASE/images/tools/pi/upgrade-pi.sh" 2>&1)"
RUN_STATUS=$?
set -e
assert_status_fail
assert_contains "$RUN_OUTPUT" "cannot run in GitHub Actions"
assert_files_unchanged pi

new_case pi-upgrade-runtime-injection
set +e
RUN_OUTPUT="$(env -i "PATH=$STUB_BIN:/usr/bin:/bin" "HOME=$CASE/home" "TMPDIR=$CASE" \
    "NODE_OPTIONS=--require=/tmp/evil.js" "$BASH_BIN" "$CASE/images/tools/pi/upgrade-pi.sh" 2>&1)"
RUN_STATUS=$?
set -e
assert_status_fail
assert_contains "$RUN_OUTPUT" "runtime injection is unsupported"
assert_files_unchanged pi

# Print an ISO-8601 UTC timestamp DAYS ago (plus optional HOURS), portable to
# GNU and BSD date.
iso_ago() { # $1 days, $2 hours
    local seconds=$(( $1 * 86400 + ${2:-0} * 3600 )) epoch
    epoch=$(( $(date -u +%s) - seconds ))
    if date -u -d "@$epoch" +%Y-%m-%dT%H:%M:%SZ >/dev/null 2>&1; then
        date -u -d "@$epoch" +%Y-%m-%dT%H:%M:%SZ
    else
        date -u -r "$epoch" +%Y-%m-%dT%H:%M:%SZ
    fi
}

single_registry="$TEST_ROOT/single-registry.json"
jq -n '{packages: {"single-pkg": {versions: "1.2.3", "dist-tags": {latest: "1.2.3"}, time: {"1.2.3": "2020-01-01T00:00:00.000Z"}}}}' \
    >"$single_registry"
run_resolver() {
    set +e
    # The -c body is deliberately single-quoted: $1/$2 are the inner bash's
    # positional parameters, not this shell's (SC2016).
    # shellcheck disable=SC2016
    RUN_OUTPUT="$(env -i \
        "PATH=$STUB_BIN:$JQ_DIR:/usr/bin:/bin" \
        "STUB_REGISTRY=${RESOLVER_REGISTRY:-$single_registry}" \
        "STUB_VIEW_FAIL=" \
        "$BASH_BIN" -c '. "$1"; resolve_npm_version "$2" "$3"' _ \
        "$REPO_ROOT/script/build/npm-pin.sh" "${RESOLVER_PACKAGE:-single-pkg}" "$1" 2>&1)"
    RUN_STATUS=$?
    set -e
}
run_resolver 1.2.3
assert_status_ok
[[ "$RUN_OUTPUT" == "1.2.3" ]] || fail "resolver returned '$RUN_OUTPUT', expected 1.2.3"
run_resolver latest
assert_status_ok
[[ "$RUN_OUTPUT" == "1.2.3" ]] || fail "resolver returned '$RUN_OUTPUT', expected 1.2.3"
run_resolver 9.9.9
assert_status_fail
assert_contains "$RUN_OUTPUT" "single-pkg@9.9.9 is not a published version"

# --- the release cooldown: `latest` is cooled, an exact version is not -------
# A tag that points at a same-day release resolves to the newest release that
# is at least AGENT_VM_RELEASE_COOLDOWN_DAYS old; a tag with no such release
# fails instead of adopting the fresh one; an explicit exact version bypasses
# the cooldown because it is a reviewed selection.
cooldown_registry="$TEST_ROOT/cooldown-registry.json"
fresh=$(iso_ago 0 1)
old=$(iso_ago 20)
jq -n --arg old "$old" --arg fresh "$fresh" '
    {packages: {
      "cooled-pkg": {"dist-tags": {latest: "1.2.3"}, versions: ["1.2.2", "1.2.3"],
                     time: {"1.2.2": $old, "1.2.3": $fresh}},
      "fresh-pkg": {"dist-tags": {latest: "1.2.3"}, versions: ["1.2.3"],
                    time: {"1.2.3": $fresh}}
    }}' >"$cooldown_registry"
RESOLVER_REGISTRY="$cooldown_registry" RESOLVER_PACKAGE=cooled-pkg run_resolver latest
assert_status_ok
[[ "$RUN_OUTPUT" == "1.2.2" ]] || fail "cooldown returned '$RUN_OUTPUT', expected 1.2.2"
RESOLVER_REGISTRY="$cooldown_registry" RESOLVER_PACKAGE=cooled-pkg run_resolver 1.2.3
assert_status_ok
[[ "$RUN_OUTPUT" == "1.2.3" ]] || fail "an exact version was cooled to '$RUN_OUTPUT'"
RESOLVER_REGISTRY="$cooldown_registry" RESOLVER_PACKAGE=fresh-pkg run_resolver latest
assert_status_fail
assert_contains "$RUN_OUTPUT" "is at least 7 days old"

# --- the helpers cannot drift out of the scripts they are meant to back -----
# The subject is each script that still stages in shell, and the shared helpers it
# sources. dsh left this table in #263: its policy is `avm-pin dsh-upgrade` and it
# sources neither helper. A row floor keeps a table that silently lost a script red.
# Each row is `script|helper list`, and every row must name the reviewed set: a row
# with an empty list, a missing helper or an extra one is a table that stopped
# asserting, not a script that stopped sourcing.
helper_scripts=(
    'images/tools/pi/upgrade-pi.sh|script/build/npm-pin.sh script/build/dockerfile-label.sh script/build/publication-handover.sh'
    'images/tools/pi/bridge/upgrade-bridge.sh|script/build/npm-pin.sh script/build/dockerfile-label.sh script/build/publication-handover.sh'
    'images/tools/pi/antigravity/upgrade-antigravity.sh|script/build/npm-pin.sh script/build/dockerfile-label.sh script/build/publication-handover.sh'
    'images/tools/opencode/plugins/upgrade-plugins.sh|script/build/npm-pin.sh script/build/dockerfile-label.sh script/build/publication-handover.sh'
)
expected_helpers=(script/build/npm-pin.sh script/build/dockerfile-label.sh script/build/publication-handover.sh)
expected_scripts=(
    images/tools/pi/upgrade-pi.sh
    images/tools/pi/bridge/upgrade-bridge.sh
    images/tools/pi/antigravity/upgrade-antigravity.sh
    images/tools/opencode/plugins/upgrade-plugins.sh
)
expected_set=$(printf '%s\n' "${expected_helpers[@]}" | sort)
[ "${#helper_scripts[@]}" -eq 4 ] || fail "the helper table has ${#helper_scripts[@]} rows, want 4"
[ "${#expected_scripts[@]}" -eq 4 ] || fail "the reviewed script set has ${#expected_scripts[@]} entries, want 4"
rows=0
seen_scripts=()
for row in "${helper_scripts[@]}"; do
    script=${row%%|*}
    helpers=${row#*|}
    [ -n "$script" ] && [ -n "$helpers" ] && [ "$script" != "$row" ] \
        || fail "malformed helper table row: $row"
    case " ${seen_scripts[*]-} " in
        *" $script "*) fail "the helper table names $script twice" ;;
    esac
    seen_scripts+=("$script")
    [ "$(printf '%s\n' $helpers | sort)" = "$expected_set" ] \
        || fail "$script's helper list is not the reviewed set: $helpers"
    for helper in "${expected_helpers[@]}"; do
        # The source operation, not the path appearing anywhere: a comment naming the
        # helper is not a script that sources it.
        grep -Fqx ". \"\$REPO_ROOT/$helper\"" "$REPO_ROOT/$script" \
            || fail "$script no longer sources the shared $helper"
    done
    rows=$((rows + 1))
done
[ "$rows" -eq 4 ] || fail "the helper table asserted $rows rows, want 4"
[ "$(printf '%s\n' "${seen_scripts[@]}" | sort)" = "$(printf '%s\n' "${expected_scripts[@]}" | sort)" ] \
    || fail "the helper table scripts are not the reviewed set: ${seen_scripts[*]}"

# --- dockerfile-label.sh: exactly one match, or fail ------------------------
# shellcheck source=/dev/null
. "$REPO_ROOT/script/build/dockerfile-label.sh"
label_probe="$TEST_ROOT/label-probe.Dockerfile"
printf 'ARG X=\nLABEL org.agent-vm.version.dsh="${AGENT_VERSION_DSH:-1.0.0}" \\\n      org.agent-vm.version.pnpm="${AGENT_VERSION_PNPM:-2.0.0}"\n' >"$label_probe"
set_version_label "$label_probe" dsh AGENT_VERSION_DSH 1.5.0
assert_label "$label_probe" 'org.agent-vm.version.dsh="${AGENT_VERSION_DSH:-1.5.0}"'
assert_label "$label_probe" 'org.agent-vm.version.pnpm="${AGENT_VERSION_PNPM:-2.0.0}"'
printf 'LABEL nothing-here\n' >"$label_probe"
set +e
set_version_label "$label_probe" dsh AGENT_VERSION_DSH 1.5.0
label_status=$?
set -e
[[ $label_status -ne 0 ]] || fail "a missing label must fail"
printf 'LABEL org.agent-vm.version.dsh="${AGENT_VERSION_DSH:-1.0.0}"\nLABEL org.agent-vm.version.dsh="${AGENT_VERSION_DSH:-1.0.0}"\n' >"$label_probe"
set +e
set_version_label "$label_probe" dsh AGENT_VERSION_DSH 1.5.0
label_status=$?
set -e
[[ $label_status -ne 0 ]] || fail "a duplicated label must fail"


echo 'upgrade-script black-box tests passed'
