#!/usr/bin/env bash
# Exercise the owning four-file publication without registry access.
#
# The publication is the shared Go owner (#262): `upgrade-plugins.sh` ends in
# `exec avm-pin publish`, so this suite drives that program through the fixture build,
# and the fixture checkout is a copy without cmd/avm-pin so the locator takes the
# binary this suite's PATH names. The seams it uses are compiled into that build alone.
#
# The mid-copy row is the reason this slice touched the plugin path at all: until #262
# the script had no signal handling and its EXIT trap deleted the backups, so a TERM
# mid-publication left a half-published tree and nothing to restore from.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/repo/images/tools" "$work/repo/images/standard" "$work/repo/script/build" "$work/bin" "$work/scratch"
cp -R "$ROOT/images/tools/opencode" "$work/repo/images/tools/"
cp -R "$ROOT/images/recipe-contract" "$work/repo/images/"
cp "$ROOT/images/standard/Dockerfile" "$work/repo/images/standard/"
cp "$ROOT/script/build/"{npm-pin,dockerfile-label,avm-pin,publication-handover,recipe-contract}.sh "$work/repo/script/build/"
# The writer on the locator's PATH route, built once with the suite-only seams.
AVM_PIN=$(bash "$ROOT/script/build/avm-pin.sh" --fixture) ||
    { echo 'opencode plugin upgrade: cannot build the fixture writer' >&2; exit 1; }
cp -p "$AVM_PIN" "$work/bin/avm-pin"
chmod +x "$work/bin/avm-pin"
cat >"$work/bin/pnpm" <<'SH'
#!/bin/sh
case "$1" in
    --version) echo 11.11.0 ;;
    view) echo '"1.4.2"' ;;
    install)
        node --input-type=module - <<'JS'
import fs from 'node:fs';
const lock = fs.readFileSync(process.env.SEED, 'utf8');
fs.writeFileSync('pnpm-lock.yaml', lock.replaceAll('1.4.1', '1.4.2'));
JS
        ;;
    *) exit 91 ;;
esac
SH
chmod +x "$work/bin/pnpm"
# The fixture repo is a checkout without a Go module, so it cannot compile the
# helper itself. Give it a composed directory inside its own root -- the
# authorization boundary for the staged prefixes -- and point the adapter at it,
# so this suite exercises the upgrade transaction rather than a Go build.
native_context=$(bash "$ROOT/script/build/recipe-contract.sh" --native)
mkdir -p "$work/repo/target/recipe-contract/native"
cp -R "$native_context/out" "$work/repo/target/recipe-contract/native/"
export RECIPE_CONTRACT_CONTEXT="$work/repo/target/recipe-contract/native"
export PATH="$work/bin:$PATH" SEED="$ROOT/images/tools/opencode/plugins/pnpm-lock.yaml"
export TMPDIR="$work/scratch"
owner="$work/repo/images/tools/opencode/plugins"
upgrade="$owner/upgrade-plugins.sh"
AUDIT=(package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256)

reset_owner() {
    cp "$ROOT/images/tools/opencode/plugins/"{package.json,pnpm-lock.yaml,pnpm-workspace.yaml,pnpm-inputs.sha256} "$owner/"
    cp "$ROOT/images/standard/Dockerfile" "$work/repo/images/standard/"
}

# run_upgrade SEAMS: one publication, with the named fixture seams, in $status.
capture="$work/capture"
run_upgrade() {
    status=0
    rm -rf "$capture"
    env -u GITHUB_ACTIONS AVM_PIN_FIXTURE_SEAMS="$1" AVM_PIN_FIXTURE_CAPTURE="$capture" \
        bash "$upgrade" 1.4.2 >"$work/log" 2>&1 || status=$?
}

# run_signalled SEAMS: start the upgrade, wait for the fixture seam to pause, then
# deliver TERM. The pause is released by the signal, not by a timer.
run_signalled() {
    : >"$work/log"
    rm -rf "$capture"
    env -u GITHUB_ACTIONS AVM_PIN_FIXTURE_SEAMS="$1" AVM_PIN_FIXTURE_CAPTURE="$capture" \
        bash "$upgrade" 1.4.2 >"$work/log" 2>&1 &
    local pid=$! waited=0
    while [ "$waited" -lt 900 ]; do
        grep -Fq 'avm-pin-fixture: paused at ' "$work/log" 2>/dev/null && break
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.1
        waited=$((waited + 1))
    done
    kill -TERM "$pid" 2>/dev/null
    status=0
    wait "$pid" || status=$?
    grep -Fq 'avm-pin-fixture: paused at ' "$work/log" ||
        { echo "opencode plugin upgrade: the seam never paused: $(cat "$work/log")" >&2; exit 1; }
}

assert_unchanged() {
    local file
    for file in "${AUDIT[@]}"; do
        cmp "$ROOT/images/tools/opencode/plugins/$file" "$owner/$file"
    done
    cmp "$ROOT/images/standard/Dockerfile" "$work/repo/images/standard/Dockerfile"
}

# GitHub Actions must be refused before any write, so a runner is refused even
# when the selection is valid. Assert that here, then clear the variable for the
# transaction cases below, which exercise the developer path.
if GITHUB_ACTIONS=true bash "$upgrade" 1.4.2 >"$work/ci-log" 2>&1; then
    echo 'opencode plugin upgrade: expected refusal under GITHUB_ACTIONS' >&2
    exit 1
fi
grep -Fq 'refusing GitHub Actions' "$work/ci-log"
cmp "$ROOT/images/tools/opencode/plugins/package.json" "$owner/package.json"
# An injected runtime is refused before any manager call or write, so this case is what
# reddens when the script's own pre-Node guard goes: no version is published and the
# four inputs stay byte-identical.
#
# The CI refusal sits above the guard and exits 1 too, so a runner that exported
# GITHUB_ACTIONS would satisfy the status check with the wrong sentence. The case clears
# the variable rather than inheriting it: what it measures is the pre-Node guard, and on
# a runner that is otherwise unreachable.
reset_owner
status=0
env -u GITHUB_ACTIONS NODE_OPTIONS=--require=/tmp/injected.js bash "$upgrade" 1.4.2 >"$work/injection-log" 2>&1 || status=$?
[ "$status" = 1 ] || { echo "opencode plugin upgrade: a preload must exit 1 (got $status): $(cat "$work/injection-log")" >&2; exit 1; }
grep -Fq 'manager runtime overrides are unsupported' "$work/injection-log" ||
    { echo "opencode plugin upgrade: no pre-Node guard: $(cat "$work/injection-log")" >&2; exit 1; }
if grep -Fq 'Pinned @openchamber' "$work/injection-log"; then
    echo 'opencode plugin upgrade: a refused injection still published' >&2
    exit 1
fi
assert_unchanged
# Successful changed selection publishes only owning inputs.
run_upgrade ''
[ "$status" = 0 ] || { echo "opencode plugin upgrade: a published selection exited $status" >&2; exit 1; }
[ "$(jq -r '.dependencies["@openchamber/opencode-claude"]' "$owner/package.json")" = 1.4.2 ]
grep -Fq 'AGENT_VERSION_OPENCODE_CLAUDE:-1.4.2' "$work/repo/images/standard/Dockerfile"
# The report is the owner's: printed only after a decided 0.
grep -Fq 'Pinned @openchamber/opencode-claude@1.4.2' "$work/log"
# The published bytes are the ones the publisher was handed, and a capture that is
# empty would make that comparison vacuous.
index=0
for file in package.json pnpm-lock.yaml pnpm-workspace.yaml pnpm-inputs.sha256; do
    [ -f "$capture/staged/$index" ] ||
        { echo "opencode plugin upgrade: the publisher was handed no destination $index" >&2; exit 1; }
    cmp "$capture/staged/$index" "$owner/$file"
    index=$((index + 1))
done
[ -f "$capture/staged/$index" ] ||
    { echo 'opencode plugin upgrade: the publisher was handed no Dockerfile' >&2; exit 1; }
cmp "$capture/staged/$index" "$work/repo/images/standard/Dockerfile"
# The regenerated lock is re-pinned deliberately and the committed checker then
# accepts the staged bytes; a pin that still matched the old lock would not.
[ "$(node "$owner/check-lock.mjs" "$owner")" = 1.4.2 ]
if cmp -s "$ROOT/images/tools/opencode/plugins/pnpm-inputs.sha256" "$owner/pnpm-inputs.sha256"; then
    echo 'opencode plugin upgrade: the pin was not refreshed with the new lock' >&2
    exit 1
fi
# A refused write restores every destination: status 1, byte-identical inputs and
# no recovery material.
reset_owner
run_upgrade 'fail-write=1'
[ "$status" = 1 ] || { echo "opencode plugin upgrade: a refused write must exit 1 (got $status)" >&2; exit 1; }
grep -Fq 'publication failed (' "$work/log"
if grep -Fq 'recovery material retained' "$work/log"; then
    echo 'opencode plugin upgrade: a restored failure retained recovery material' >&2
    exit 1
fi
assert_unchanged
# A restore that cannot put the lock back is status 3: the material is retained,
# printed and authoritative.
reset_owner
run_upgrade 'fail-write=1,fail-restore=1'
[ "$status" = 3 ] || { echo "opencode plugin upgrade: an incomplete rollback must exit 3 (got $status)" >&2; exit 1; }
grep -Fq 'restore incomplete (' "$work/log"
recovery=$(sed -n 's/^recovery material retained at //p' "$work/log")
retained_owner=$(sed -n 's/^owner scratch retained at //p' "$work/log")
[ -n "$recovery" ] && [ -d "$recovery" ]
[ -n "$retained_owner" ] && [ -d "$retained_owner" ]
[ -f "$recovery/backup/.complete" ]
cmp "$ROOT/images/tools/opencode/plugins/pnpm-lock.yaml" "$recovery/backup/1"
[ -f "$retained_owner/plugins/pnpm-inputs.sha256" ]
rm -rf "$recovery" "$retained_owner"
# The pin participates in the same transaction: a failure while publishing it
# restores every staged input, so a half-published pin can never ship.
reset_owner
run_upgrade 'fail-write=3'
[ "$status" = 1 ] || { echo "opencode plugin upgrade: a failed pin write must exit 1 (got $status)" >&2; exit 1; }
assert_unchanged
# A TERM after the lock landed restores every destination and keeps the complete
# backup set. This is the row #262 added: before it the script had no signal
# handling and its EXIT trap deleted the backups.
reset_owner
run_signalled 'pause-at=publish:1'
[ "$status" = 143 ] || { echo "opencode plugin upgrade: a TERM mid-publication must exit 143 (got $status): $(cat "$work/log")" >&2; exit 1; }
grep -Fq 'publication interrupted; sources restored' "$work/log"
if grep -Fq 'Pinned @openchamber' "$work/log"; then
    echo 'opencode plugin upgrade: the report was printed by an interrupted run' >&2
    exit 1
fi
assert_unchanged
recovery=$(sed -n 's/^recovery material retained at //p' "$work/log")
[ -n "$recovery" ] && [ -d "$recovery" ]
for index in 0 1 2 3 4; do
    [ -f "$recovery/backup/$index" ]
done
cmp "$ROOT/images/tools/opencode/plugins/pnpm-lock.yaml" "$recovery/backup/1"
rm -rf "$recovery"
echo 'opencode plugin upgrade: five-input publication, inclusive rollback, status-3 recovery, mid-publication signal passed'
