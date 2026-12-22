#!/usr/bin/env bash
# Black-box contract tests for the stable `claude` agent wrapper
# (images/tools/claude/claude.sh).
#
# No Docker and no real Claude: a fake native binary on AGENT_VM_CLAUDE_BIN
# records argv, stdin, and environment. Every invocation sets all three seams to
# case-local paths so a host that is itself an agent-vm guest can never reach the
# production state directory.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WRAPPER="$REPO_ROOT/images/tools/claude/claude.sh"
# shellcheck source=script/test/file-mode.sh disable=SC1091
source "$REPO_ROOT/script/test/file-mode.sh"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/claude-wrapper-test.XXXXXX")"
trap 'rm -rf "$TEST_ROOT"' EXIT

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

CASE=""
RUN_STATUS=0
CASE_SEED_DIR=""
CASE_STATE_DIR=""
CASE_RUN_PATH=""
CASE_EXTRA_ENV=""

new_case() {
    CASE="$TEST_ROOT/$1"
    mkdir -p "$CASE/node-bin"
    ln -s "$(command -v node)" "$CASE/node-bin/node"
    CASE_RUN_PATH="$CASE/node-bin:/usr/bin:/bin"
    CASE_SEED_DIR="$CASE/seed"
    CASE_STATE_DIR="$CASE/state/claude"
    CASE_EXTRA_ENV=""
    mkdir -p "$CASE"
    : >"$CASE/log"
    : >"$CASE/stdin"
    : >"$CASE/env"
    FAKE_EXIT_STATUS=""
    cat >"$CASE/fake-claude" <<'NATIVE'
#!/usr/bin/env bash
{
    printf 'claude'
    for arg in "$@"; do
        printf ' <%s>' "$arg"
    done
    printf '\n'
} >>"$FAKE_LOG"
printf 'CASE_ENV=%s\n' "${CASE_ENV-<unset>}" >"$CASE_ENV"
cat >>"$CASE_STDIN"
printf 'ran\n' >"$CASE_ENTRY_WITNESS"
exit "${FAKE_EXIT_STATUS:-0}"
NATIVE
    chmod 0755 "$CASE/fake-claude"
}

run_wrapper() {
    local -a env_args=(
        "PATH=$CASE_RUN_PATH"
        "AGENT_VM_CLAUDE_BIN=$CASE/fake-claude"
        "AGENT_VM_CLAUDE_SEED_DIR=$CASE_SEED_DIR"
        "AGENT_VM_CLAUDE_STATE_DIR=$CASE_STATE_DIR"
        "FAKE_LOG=$CASE/log"
        "CASE_STDIN=$CASE/stdin"
        "CASE_ENV=$CASE/env"
        "CASE_ENTRY_WITNESS=$CASE/entry-ran"
        "FAKE_EXIT_STATUS=${FAKE_EXIT_STATUS-}"
    )
    if [[ -n "$CASE_EXTRA_ENV" ]]; then
        env_args+=("$CASE_EXTRA_ENV")
    fi
    set +e
    env -i "${env_args[@]}" sh "$WRAPPER" "$@" </dev/null 2>"$CASE/stderr"
    RUN_STATUS=$?
    set -e
}

assert_argv_is() {
    local expected="claude"
    local token
    for token in "$@"; do
        expected+=" <$token>"
    done
    local actual
    actual="$(cat "$CASE/log")"
    [[ "$actual" == "$expected" ]] \
        || fail "argv mismatch: expected [$expected] got [$actual]"
}

setup_seed() {
    mkdir -p "$CASE/seed/plugins"
    printf 'fixture\n' >"$CASE/seed/plugins/fixture"
    cat >"$CASE/seed/settings.json" <<'JSON'
{
  "enabledPlugins": {"seed": true, "user": false},
  "extraKnownMarketplaces": {"seed": {"source": "fixture"}}
}
JSON
    chmod 0644 "$CASE/seed/settings.json"
    mkdir -p "$(dirname "$CASE_STATE_DIR")"
}

assert_newline() {
    local last
    last="$(tail -c 1 "$1" | od -An -tx1 | tr -d ' \n')"
    [[ "$last" == 0a ]] || fail "$1 does not end with a newline (got [$last])"
}

# --- exec fidelity -----------------------------------------------------------

new_case exec-fidelity
run_wrapper -- "-a b" "*" ""
[[ $RUN_STATUS -eq 0 ]] || fail "exec-fidelity failed: $RUN_STATUS"
assert_argv_is -- "-a b" "*" ""
[[ ! -e "$CASE_STATE_DIR" ]] || fail 'no state should be created when parent is absent'
[[ ! -e "$CASE/state" ]] || fail 'state parent must not be created'

new_case exec-exit-status
FAKE_EXIT_STATUS=42
run_wrapper
[[ $RUN_STATUS -eq 42 ]] || fail "exit status was $RUN_STATUS, expected 42"

new_case stdin-passthrough
printf 'hello from stdin\n' | env -i \
    "PATH=$CASE_RUN_PATH" \
    "AGENT_VM_CLAUDE_BIN=$CASE/fake-claude" \
    "AGENT_VM_CLAUDE_SEED_DIR=$CASE_SEED_DIR" \
    "AGENT_VM_CLAUDE_STATE_DIR=$CASE_STATE_DIR" \
    "FAKE_LOG=$CASE/log" \
    "CASE_STDIN=$CASE/stdin" \
    "CASE_ENV=$CASE/env" \
    "CASE_ENTRY_WITNESS=$CASE/entry-ran" \
    "FAKE_EXIT_STATUS=" \
    sh "$WRAPPER"
[[ "$(cat "$CASE/stdin")" == 'hello from stdin' ]] \
    || fail 'piped stdin did not reach the native binary'

# --- seeding -----------------------------------------------------------------

new_case seed-fresh
setup_seed
mkdir -p "$CASE_STATE_DIR"
printf '{"enabledPlugins":{"user":true},"keep":42}\n' >"$CASE_STATE_DIR/settings.json"
chmod 0600 "$CASE_STATE_DIR/settings.json"
cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
run_wrapper
[[ $RUN_STATUS -eq 0 ]] || fail "seed-fresh failed: $RUN_STATUS"
assert_argv_is
[[ -f "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'plugin fixture was not copied'
cmp -s "$CASE/seed/plugins/fixture" "$CASE_STATE_DIR/plugins/fixture" \
    || fail 'plugin fixture content differs'
node -e '
const fs = require("fs");
const path = process.argv[1];
const raw = fs.readFileSync(path, "utf8");
if (!raw.endsWith("\n")) process.exit(1);
const cfg = JSON.parse(raw);
if (cfg.keep !== 42) process.exit(1);
if (cfg.enabledPlugins.user !== true || cfg.enabledPlugins.seed !== true) process.exit(1);
if (cfg.extraKnownMarketplaces.seed.source !== "fixture") process.exit(1);
' "$CASE_STATE_DIR/settings.json" || fail 'seed-fresh merged settings wrong'
mode="$(file_mode "$CASE_STATE_DIR/settings.json")" || fail 'cannot read settings mode'
[[ "$mode" == 600 ]] || fail "seed-fresh lost mode 600 (got $mode)"
assert_newline "$CASE_STATE_DIR/settings.json"

new_case seed-fresh-mode
setup_seed
mkdir -p "$CASE_STATE_DIR"
run_wrapper
[[ $RUN_STATUS -eq 0 ]] || fail "seed-fresh-mode failed: $RUN_STATUS"
mode="$(file_mode "$CASE_STATE_DIR/settings.json")" || fail 'cannot read settings mode'
[[ "$mode" == 644 ]] || fail "seed-fresh-mode expected default 644 (got $mode)"
node -e '
const cfg = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"));
if (cfg.enabledPlugins.seed !== true) process.exit(1);
if (cfg.enabledPlugins.user !== false) process.exit(1);
' "$CASE_STATE_DIR/settings.json" || fail 'seed-fresh-mode merge wrong'
assert_newline "$CASE_STATE_DIR/settings.json"
assert_argv_is

new_case seed-no-state-parent
setup_seed
rm -rf "$CASE/state"
run_wrapper
[[ ! -e "$CASE/state" ]] || fail 'absent state parent was created'
assert_argv_is

new_case seed-idempotent
setup_seed
mkdir -p "$CASE_STATE_DIR"
run_wrapper
cp "$CASE_STATE_DIR/settings.json" "$CASE/first-settings.json"
find "$CASE_STATE_DIR/plugins" -exec ls -ld {} + >"$CASE/first-plugins.txt"
: >"$CASE/log"
run_wrapper
cmp -s "$CASE/first-settings.json" "$CASE_STATE_DIR/settings.json" \
    || fail 'settings changed on second invocation'
find "$CASE_STATE_DIR/plugins" -exec ls -ld {} + >"$CASE/second-plugins.txt"
cmp -s "$CASE/first-plugins.txt" "$CASE/second-plugins.txt" \
    || fail 'plugins changed on second invocation'
assert_argv_is

new_case seed-plugins-existing
setup_seed
mkdir -p "$CASE_STATE_DIR/plugins"
printf '{"user":true}\n' >"$CASE_STATE_DIR/settings.json"
cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
run_wrapper
[[ ! -e "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'seed copied over existing plugins dir'
cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
    || fail 'settings changed when plugins already existed'
assert_argv_is

new_case seed-missing-plugins
mkdir -p "$CASE/seed" "$(dirname "$CASE_STATE_DIR")"
cp /dev/null "$CASE/seed/settings.json"
printf '{"provider":{}}\n' >"$CASE/seed/settings.json"
run_wrapper
[[ ! -e "$CASE_STATE_DIR" ]] || fail 'state created without seed plugins'
assert_argv_is

new_case seed-malformed-state
setup_seed
for malformed in '{not json' '  "scalar"  ' '[1, 2]'; do
    rm -rf "$CASE_STATE_DIR"
    mkdir -p "$CASE_STATE_DIR"
    printf '%s\n' "$malformed" >"$CASE_STATE_DIR/settings.json"
    cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
    rm -rf "$CASE_STATE_DIR/plugins"
    : >"$CASE/log"
    run_wrapper
    [[ $RUN_STATUS -eq 0 ]] || fail "seed-malformed-state [$malformed] failed: $RUN_STATUS"
    cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
        || fail "malformed state [$malformed] was modified"
    [[ -f "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'plugins were not copied'
    assert_argv_is
done

new_case seed-malformed-seed
for malformed in '{not json' '"scalar"' '[]'; do
    rm -rf "$CASE/seed" "$CASE_STATE_DIR"
    mkdir -p "$CASE/seed/plugins" "$(dirname "$CASE_STATE_DIR")"
    printf 'fixture\n' >"$CASE/seed/plugins/fixture"
    printf '%s\n' "$malformed" >"$CASE/seed/settings.json"
    : >"$CASE/log"
    run_wrapper
    [[ $RUN_STATUS -eq 0 ]] || fail "seed-malformed-seed [$malformed] failed"
    [[ ! -e "$CASE_STATE_DIR/settings.json" ]] \
        || fail "malformed seed [$malformed] created state settings"
    [[ -f "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'plugins were not copied'
    assert_argv_is
done

new_case seed-nested-shape
setup_seed
for key in enabledPlugins extraKnownMarketplaces; do
    rm -rf "$CASE_STATE_DIR" "$CASE/seed"
    setup_seed
    mkdir -p "$CASE_STATE_DIR"
    printf '{"%s":"x","keep":1}\n' "$key" >"$CASE_STATE_DIR/settings.json"
    cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
    : >"$CASE/log"
    run_wrapper
    cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
        || fail "non-object state $key was modified"
    assert_argv_is

    rm -rf "$CASE_SEED_DIR" "$CASE_STATE_DIR"
    setup_seed
    mkdir -p "$CASE_STATE_DIR"
    printf '{"keep":1}\n' >"$CASE_STATE_DIR/settings.json"
    printf '{"%s":[]}\n' "$key" >"$CASE/seed/settings.json"
    cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
    : >"$CASE/log"
    run_wrapper
    cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
        || fail "non-object seed $key was merged"
    assert_argv_is
done

new_case seed-claim-lost
setup_seed
mkdir -p "$CASE_STATE_DIR"
printf '{"user":true}\n' >"$CASE_STATE_DIR/settings.json"
cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
# Simulate a concurrent winner between the pre-check and the claiming mkdir.
real_mkdir="$(command -v mkdir)"
mkdir -p "$CASE/shim-bin"
cat >"$CASE/shim-bin/mkdir" <<EOF
#!/bin/sh
if [ "\$1" = "$CASE_STATE_DIR/plugins" ]; then
    "$real_mkdir" "\$1"
fi
exec "$real_mkdir" "\$@"
EOF
chmod 0755 "$CASE/shim-bin/mkdir"
CASE_RUN_PATH="$CASE/shim-bin:$CASE_RUN_PATH"
run_wrapper
[[ -z "$(ls -A "$CASE_STATE_DIR/plugins")" ]] || fail 'lost claim still copied content'
[[ ! -e "$CASE_STATE_DIR/plugins/plugins" ]] || fail 'seed nested plugins under plugins'
cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
    || fail 'lost claim modified settings'
assert_argv_is

new_case seed-existing-no-mkdir
setup_seed
mkdir -p "$CASE_STATE_DIR/plugins"
printf '{"user":true}\n' >"$CASE_STATE_DIR/settings.json"
cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
# Existing plugins must exit at the pre-check without attempting any mkdir.
real_mkdir="$(command -v mkdir)"
mkdir -p "$CASE/shim-bin"
cat >"$CASE/shim-bin/mkdir" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >> "$CASE/mkdir-called"
exec "$real_mkdir" "\$@"
EOF
chmod 0755 "$CASE/shim-bin/mkdir"
CASE_RUN_PATH="$CASE/shim-bin:$CASE_RUN_PATH"
run_wrapper
[[ ! -e "$CASE/mkdir-called" ]] || fail 'existing plugins still attempted mkdir'
[[ ! -e "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'seed copied over existing plugins dir'
cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
    || fail 'settings changed when plugins already existed'
assert_argv_is

new_case seed-copy-nesting
setup_seed
mkdir -p "$CASE_STATE_DIR"
run_wrapper
: >"$CASE/log"
run_wrapper
[[ ! -e "$CASE_STATE_DIR/plugins/plugins" ]] || fail 'plugins/plugins nested after repeat'
assert_argv_is

new_case seed-unique-temp
setup_seed
mkdir -p "$CASE_STATE_DIR"
# A stale/concurrent fixed sibling must not collide with the unique temp path.
fixed_tmp="$CASE_STATE_DIR/settings.json.agent-vm.tmp"
mkdir "$fixed_tmp"
printf 'sentinel\n' >"$fixed_tmp/sentinel"
run_wrapper
[[ $RUN_STATUS -eq 0 ]] || fail "seed-unique-temp failed: $RUN_STATUS"
[[ -f "$CASE_STATE_DIR/settings.json" ]] || fail 'unique temp seeding did not write settings'
[[ "$(cat "$fixed_tmp/sentinel")" == sentinel ]] || fail 'seeding touched the fixed temp path'
node -e 'const c=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8")); if(c.enabledPlugins.seed!==true) process.exit(1)' "$CASE_STATE_DIR/settings.json" ||
    fail 'seed-unique-temp settings merge failed'
assert_argv_is

new_case seed-write-failure
setup_seed
mkdir -p "$CASE_STATE_DIR"
{
    printf '{"keep":42,"padding":"'
    head -c 4096 /dev/zero | tr '\0' 'x'
    printf '"}\n'
} >"$CASE_STATE_DIR/settings.json"
cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
( ulimit -f 1; run_wrapper; printf '%s' "$RUN_STATUS" >"$CASE/status" ) || true
[[ "$(cat "$CASE/status" 2>/dev/null)" == 0 ]] \
    || fail "seed-write-failure wrapper exited $(cat "$CASE/status" 2>/dev/null)"
cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
    || fail 'failed write modified original settings'
leftovers="$(find "$CASE_STATE_DIR" -name '*.agent-vm.*.tmp' -print)"
[[ -z "$leftovers" ]] || fail "failed write left temp files: $leftovers"
[[ -f "$CASE/entry-ran" ]] || fail 'native binary did not run after write failure'

new_case seed-node-missing
setup_seed
mkdir -p "$CASE_STATE_DIR"
printf '{"keep":42}\n' >"$CASE_STATE_DIR/settings.json"
cp "$CASE_STATE_DIR/settings.json" "$CASE/original-settings.json"
mkdir -p "$CASE/no-node-bin"
for tool in sh env bash mkdir cp dirname; do
    ln -s "$(command -v "$tool")" "$CASE/no-node-bin/$tool"
done
CASE_RUN_PATH="$CASE/no-node-bin"
run_wrapper
[[ $RUN_STATUS -eq 0 ]] || fail "seed-node-missing failed: $RUN_STATUS"
[[ -f "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'plugins were not copied without node'
cmp -s "$CASE/original-settings.json" "$CASE_STATE_DIR/settings.json" \
    || fail 'settings changed without node'
assert_argv_is

new_case seed-node-missing-no-state-settings
setup_seed
mkdir -p "$CASE_STATE_DIR"
mkdir -p "$CASE/no-node-bin"
for tool in sh env bash mkdir cp dirname; do
    ln -s "$(command -v "$tool")" "$CASE/no-node-bin/$tool"
done
CASE_RUN_PATH="$CASE/no-node-bin"
run_wrapper
[[ $RUN_STATUS -eq 0 ]] || fail "seed-node-missing-no-state failed: $RUN_STATUS"
[[ -f "$CASE_STATE_DIR/plugins/fixture" ]] || fail 'plugins were not copied'
[[ ! -e "$CASE_STATE_DIR/settings.json" ]] || fail 'settings created without node'
assert_argv_is

# --- production defaults ------------------------------------------------------

grep -Fq 'AGENT_VM_CLAUDE_BIN:-/opt/agent/.local/bin/claude}"' "$WRAPPER" ||
    fail 'production Claude binary default is missing'
grep -Fq 'AGENT_VM_CLAUDE_SEED_DIR:-/opt/agent-vm/claude-seed}"' "$WRAPPER" ||
    fail 'production seed directory default is missing'
grep -Fq 'AGENT_VM_CLAUDE_STATE_DIR:-/agent-vm-state/claude}"' "$WRAPPER" ||
    fail 'production state directory default is missing'
# shellcheck disable=SC2016  # literal wrapper text
if ! grep -Fq 'exec "$CLAUDE_BIN" "$@"' "$WRAPPER"; then
    fail 'wrapper no longer execs the native binary'
fi
if grep -Fq 'seed.d' "$WRAPPER"; then
    fail 'wrapper must not reference seed.d'
fi

echo 'claude-wrapper black-box tests passed'
