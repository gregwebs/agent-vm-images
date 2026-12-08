#!/usr/bin/env bash
# Black-box tests for script/build/agent-versions.sh, the EXPLICIT developer
# write tool that resolves each single-slot installer layer's current upstream
# release and stages the reviewed exact default in its Dockerfile.
#
# No network and no repository writes: a fake `curl` (GitHub, the claude channel
# and Google's two agy updater manifests) and a fake `npm` (OpenCode and Copilot
# dist-tags) answer from environment variables, and every run targets a
# `--repo-root` fixture tree of Dockerfiles with one `ARG AGENT_VERSION_*=<old>`
# line each. The real `jq` is used, since the JSON extraction is part of what is
# under test.
#
# Since #97 a write run also stages and publishes the Codex payload closure (pin,
# four evidence files, Dockerfile) as ONE transaction; since #131 it publishes agy's
# closure (pin, three evidence files, Dockerfile) as its own transaction first; and
# since #98 it publishes claude's closure (pin, two evidence files, Dockerfile) as
# its own transaction between them, because the Codex publication refuses a staged
# Claude ARG difference. The fixture repository therefore carries committed OLD
# closures for all three. All three writers are compiled binaries (`avm-pin agy`,
# `avm-pin codex` and `avm-pin claude`, reached through `script/dev/pin-*.sh`): this
# suite passes each of them a served upstream tree (`--fixture-upstream DIR`, laid
# out as `<host>/<path>`) and, for codex, a fixture verifier (`--cosign FILE`) that
# reports the reviewed version; claude additionally gets the throwaway review
# signer (`--signer FPR`). Nothing else is injected -- no adapter module and no
# environment seam. Everything else -- schema, evidence hashing, archive preflight,
# signature verification, the fixed destination lists, the publication transaction
# and every status -- is production code.
#
# The publication fault cases (a partial write, the six signal windows, a refused
# restore and an unwritable recovery record) are not here: they live where the
# transaction does, in `internal/publication`. The agy and Codex staging, CI and
# destination rules live in `internal/agywriter` and `internal/codewriter`. A case
# cannot inject a fault into a compiled writer, so what is left here is the
# bumper's own contract: staging several owners and publishing them as one
# transaction, the byte-identical no-op, a refusal that leaves every byte and mode
# identical, and the ordering and destination reports.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
. "$REPO_ROOT/script/test/file-mode.sh"
SCRIPT="$REPO_ROOT/script/build/agent-versions.sh"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/agent-versions-test.XXXXXX")"
TEST_ROOT="$(cd "$TEST_ROOT" && pwd -P)"
# A Go module cache is read-only by design, so the fixture trees it lands in need
# their mode restored before the run's scratch can be removed.
trap 'chmod -R u+w "$TEST_ROOT" 2>/dev/null; rm -rf "$TEST_ROOT"' EXIT

REAL_JQ="$(command -v jq || true)"
[[ -n "$REAL_JQ" ]] || { echo "FAIL: jq is required" >&2; exit 1; }
JQ_DIR="$(dirname "$REAL_JQ")"
REAL_CP="$(command -v cp || true)"
[[ -n "$REAL_CP" ]] || { echo "FAIL: mv is required" >&2; exit 1; }
BASH_BIN="${BASH:-/bin/bash}"

# Upstream responses the fake curl/npm serve by default. The fixture Dockerfile
# defaults below are different, so the happy path rewrites all four. claude's
# channel default is the committed version on purpose: only the cases that are
# about a Claude publication serve a newer one, so an unrelated failure's
# snapshot stays comparable.
DEFAULT_CODEX='{"tag_name":"rust-v0.30.0"}'
DEFAULT_OPENCODE='2.2.3'
DEFAULT_CLAUDE='1.0.100'
DEFAULT_COPILOT='0.1.30'

FIXTURE_OLD_CODEX='rust-v0.29.9'
DEFAULT_CODEX_RELEASE='rust-v0.30.0'
FIXTURE_OLD_OPENCODE='v2.2.2'
FIXTURE_OLD_CLAUDE='1.0.99'
FIXTURE_OLD_COPILOT='0.1.29'
# agy is the one tool whose release is resolved from a manifest rather than a
# tag; the committed fixture closure and the served one are one minor apart.
FIXTURE_OLD_AGY='1.4.10'
DEFAULT_AGY_RELEASE='1.4.11'
# claude resolves its version from the native channel and publishes a signed
# closure; its committed fixture closure and the served one are one patch apart.
CLAUDE_FIXTURES="$TEST_ROOT/claude-fixtures"
CLAUDE_SIGNER="$TEST_ROOT/claude-signer"

STUB_BIN="$TEST_ROOT/bin"
mkdir -p "$STUB_BIN"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

# Print an ISO-8601 UTC timestamp DAYS ago (plus optional HOURS), portable to
# GNU and BSD date. The cooldown fixtures are far from the 7-day boundary (20
# days old, 1 hour old), so a run cannot race the cutoff.
iso_ago() { # $1 days, $2 hours
    local seconds=$(( $1 * 86400 + ${2:-0} * 3600 )) epoch
    epoch=$(( $(date -u +%s) - seconds ))
    if date -u -d "@$epoch" +%Y-%m-%dT%H:%M:%SZ >/dev/null 2>&1; then
        date -u -d "@$epoch" +%Y-%m-%dT%H:%M:%SZ
    else
        date -u -r "$epoch" +%Y-%m-%dT%H:%M:%SZ
    fi
}

# The Claude writer is a compiled binary behind a `.sh` wrapper, so the fixture
# environment needs the Go toolchain and one build cache shared by every case: a
# per-case HOME would otherwise recompile the module from scratch each time.
# It goes on the fixture PATH ahead of /usr/bin because the toolchain named by
# go.mod has to be the one that is already installed: a `go` that is too old would
# make GOTOOLCHAIN=auto download one, and this suite reaches no network at all.
GO_DIR="$(cd "$(dirname "$(command -v go || true)")" 2>/dev/null && pwd -P)"
[[ -n "$GO_DIR" && -x "$GO_DIR/go" ]] || fail "go is required to build the Claude writer"
GOCACHE_DIR="$TEST_ROOT/gocache"
mkdir -p "$GOCACHE_DIR"
# The module cache is shared with the invoking environment for the same reason as
# GOCACHE: a per-case HOME would make every build look for the toolchain go.mod
# names in an empty cache and fetch it again, once per case, over the network this
# suite claims not to use.
GOMOD_CACHE="$(go env GOMODCACHE)"

assert_contains() {
    [[ "$1" == *"$2"* ]] || fail "expected output to contain: $2 (got: $1)"
}

assert_not_contains() {
    [[ "$1" != *"$2"* ]] || fail "expected output NOT to contain: $2 (got: $1)"
}

assert_status_fail() {
    [[ $RUN_STATUS -ne 0 ]] || fail "expected failure, got success: $RUN_OUTPUT"
}

assert_log_empty() {
    [[ ! -s "$CASE/log" ]] || fail "expected no network query, got: $(cat "$CASE/log")"
}

# The exact line count of PATTERN in FILE. grep -c prints 0 on no match; the
# `|| true` keeps set -e from aborting before we can read the count.
count_lines() {
    grep -c "$1" "$2" || true
}

cat >"$STUB_BIN/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
url="${@: -1}"
printf '%s\n' "$*" >>"${STUB_LOG:-/dev/null}"
[[ "${STUB_CURL_FAIL:-}" == 1 ]] && exit 1
case "$url" in
    *openai/codex*) printf '%s' "${STUB_CODEX-}" ;;
    *claude-code-releases/latest*) printf '%s' "${STUB_CLAUDE-}" ;;
    */manifests/linux_amd64.json) printf '%s\n' "${STUB_AGY_AMD64-}" ;;
    */manifests/linux_arm64.json) printf '%s\n' "${STUB_AGY_ARM64-}" ;;
    *) echo "stub curl: unexpected url: $url" >&2; exit 22 ;;
esac
SH
cat >"$STUB_BIN/npm" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${STUB_LOG:-/dev/null}"
[[ "${STUB_NPM_FAIL:-}" == 1 ]] && exit 1
# cooldown_doc emits the registry document the cooldown step reads. The default
# publishes only the ceiling, long ago, so the ceiling is selected unchanged; a
# case that needs a fresh release sets a STUB_<TOOL>_TIME map instead.
cooldown_doc() { # $1 tool, $2 ceiling
    local override
    case "$1" in
        codex) override=${STUB_CODEX_TIME:-} ;;
        opencode) override=${STUB_OPENCODE_TIME:-} ;;
        claude) override=${STUB_CLAUDE_TIME:-} ;;
        copilot) override=${STUB_COPILOT_TIME:-} ;;
    esac
    if [ -n "$override" ]; then
        printf '%s' "$override" | jq -c '{versions: keys_unsorted, time: .}'
    else
        jq -cn --arg v "$2" '{versions: [$v], time: {($v): "2020-01-01T00:00:00.000Z"}}'
    fi
}
case "$*" in
    'view @opencode/cli dist-tags.latest') printf '%s\n' "${STUB_OPENCODE-}" ;;
    'view @github/copilot dist-tags.latest') printf '%s\n' "${STUB_COPILOT-}" ;;
    'view @openai/codex versions time --json')
        ceiling=$(printf '%s' "${STUB_CODEX-}" | jq -r '.tag_name // empty' 2>/dev/null | sed -e 's/^rust-v//' -e 's/^v//' || true)
        cooldown_doc codex "$ceiling"
        ;;
    'view @opencode/cli versions time --json') cooldown_doc opencode "${STUB_OPENCODE-}" ;;
    'view @anthropic-ai/claude-code versions time --json') cooldown_doc claude "${STUB_CLAUDE-}" ;;
    'view @github/copilot versions time --json') cooldown_doc copilot "${STUB_COPILOT-}" ;;
    *) exit 1 ;;
esac
SH
# Partial-write injection distinguishes publication from backup restoration.
cat >"$STUB_BIN/cp" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
src=${@: -2:1}; target=${@: -1}
if [[ "$target" == "${STUB_CP_FAIL_DEST:-}" ]]; then
    if [[ "$src" == */publish-backup/* ]]; then
        [[ "${STUB_ROLLBACK_FAIL:-}" == 1 ]] && exit 9
    else
        printf partial >"$target"
        exit 8
    fi
fi
exec "$REAL_CP" "$@"
SH
# The reviewed verifier's exact-version report. The owner writer only asks for the
# version (the verification seam is injected), so this is the whole stub.
cat >"$STUB_BIN/cosign" <<'SH'
#!/bin/sh
if [ "${1:-}" = version ]; then printf '{"gitVersion":"v2.4.1"}\n'; exit 0; fi
exit 0
SH
chmod +x "$STUB_BIN/curl" "$STUB_BIN/npm" "$STUB_BIN/cp" "$STUB_BIN/cosign"

CASE=""
FIXTURE_ROOT=""

codex_native_body_file() { # $1 release, $2 out
    printf 'printf "codex-cli %s\\n"\n' "${1#rust-v}" >"$2"
}

write_dockerfile() { # $1 = tool, remaining args = lines
    local tool="$1" dir line
    shift
    dir="$FIXTURE_ROOT/images/standard"
    mkdir -p "$dir"
    local arg
    arg="AGENT_VERSION_$(printf '%s' "$tool" | tr '[:lower:]' '[:upper:]')"
    if [ -f "$dir/Dockerfile" ]; then
        grep -v "^ARG ${arg}=" "$dir/Dockerfile" >"$dir/next" || true
        mv "$dir/next" "$dir/Dockerfile"
    fi
    for line in "$@"; do printf '%s\n' "$line" >>"$dir/Dockerfile"; done
}

# One publisher run per release, built once by the owner suite and reused: the
# fixture repository checks in the OLD closure and the transport serves the
# published bytes of whichever release a case selects. The builder is the owner
# suite's own (`script/dev/avm-test.sh`), so the bytes served here are the bytes
# that suite holds a writer to.
AGY_FIXTURES="$TEST_ROOT/agy-fixtures"
agy_fixture() { # $1 = version -> directory holding source/ (closure) and assets/
    local directory="$AGY_FIXTURES/$1"
    if [[ ! -d "$directory" ]]; then
        bash "$REPO_ROOT/script/dev/avm-test.sh" write-fixture \
            --tool agy --dir "$directory" --version "$1" >/dev/null ||
            fail "cannot build the agy $1 fixture"
    fi
    printf '%s\n' "$directory"
}

claude_fixture() { # $1 = version -> directory holding closure/ and upstream/
    local directory="$CLAUDE_FIXTURES/$1"
    if [[ ! -d "$directory" ]]; then
        bash "$REPO_ROOT/script/dev/avm-test.sh" write-fixture --tool claude \
            --dir "$directory" --version "$1" --signer "$CLAUDE_SIGNER" >/dev/null ||
            fail "cannot build the claude $1 fixture"
    fi
    printf '%s\n' "$directory"
}

# The build tool resolves each writer from the repository it publishes into, and a
# fixture repository is not a Go checkout. This wrapper is three lines of `exec`: it
# forwards to the real `script/dev/pin-claude.sh` in the repository under test and
# adds the two seams a fixture needs -- the served upstream tree and the throwaway
# review signer -- to whatever the builder passed.
write_claude_writer() {
    mkdir -p "$FIXTURE_ROOT/script/dev"
    {
        printf '#!/usr/bin/env bash\n'
        printf 'exec bash %q --fixture-upstream %q --signer %q "$@"\n' \
            "$REPO_ROOT/script/dev/pin-claude.sh" \
            "$CASE/claude-upstream" \
            "$(cat "$CLAUDE_SIGNER/fingerprint")"
    } >"$FIXTURE_ROOT/script/dev/pin-claude.sh"
    chmod 0755 "$FIXTURE_ROOT/script/dev/pin-claude.sh"
}

reset_fixture() {
    FIXTURE_ROOT="$CASE/repo"
    rm -rf "$FIXTURE_ROOT"
    mkdir -p "$FIXTURE_ROOT"
    write_dockerfile codex "ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}"
    write_dockerfile opencode "ARG AGENT_VERSION_OPENCODE=${FIXTURE_OLD_OPENCODE}"
    write_dockerfile claude "ARG AGENT_VERSION_CLAUDE=${FIXTURE_OLD_CLAUDE}"
    write_dockerfile copilot "ARG AGENT_VERSION_COPILOT=${FIXTURE_OLD_COPILOT}"
    write_dockerfile agy "ARG AGENT_VERSION_AGY=${FIXTURE_OLD_AGY}"
    # shellcheck disable=SC2016 # literal Dockerfile interpolation
    printf 'LABEL org.agent-vm.version.pi="${AGENT_VERSION_PI:-0.87.1}"\n' >>"$FIXTURE_ROOT/images/standard/Dockerfile"
    mkdir -p "$FIXTURE_ROOT/images/pnpm" "$FIXTURE_ROOT/images/tools/dsh"
    cp "$REPO_ROOT/images/pnpm/pin.json" "$FIXTURE_ROOT/images/pnpm/pin.json"
    cp "$REPO_ROOT"/images/tools/dsh/package.json "$REPO_ROOT"/images/tools/dsh/pnpm-lock.yaml \
        "$REPO_ROOT"/images/tools/dsh/pnpm-workspace.yaml "$REPO_ROOT"/images/tools/dsh/pnpm-inputs.sha256 \
        "$FIXTURE_ROOT/images/tools/dsh/"
    # The committed OLD closure plus the fixture's own writer entry point.
    mkdir -p "$FIXTURE_ROOT/images/tools/codex" "$FIXTURE_ROOT/script/dev"
    codex_native_body_file "$FIXTURE_OLD_CODEX" "$CASE/native-committed.sh"
    bash "$REPO_ROOT/script/dev/avm-test.sh" write-installer-fixture --tool codex \
        --dir "$CASE/codex-committed" --release "$FIXTURE_OLD_CODEX" \
        --target x86_64-unknown-linux-musl \
        --native-script "$CASE/native-committed.sh" >/dev/null
    cp "$CASE/codex-committed/source/pin.json" "$FIXTURE_ROOT/images/tools/codex/"
    cp -R "$CASE/codex-committed/source/evidence" "$FIXTURE_ROOT/images/tools/codex/"
    write_codex_writer
    # agy: one committed OLD closure plus the fixture's own writer entry point.
    AGY_COMMITTED="$(agy_fixture "$FIXTURE_OLD_AGY")/source/images/tools/agy"
    mkdir -p "$FIXTURE_ROOT/images/tools/agy"
    cp "$AGY_COMMITTED/pin.json" "$FIXTURE_ROOT/images/tools/agy/"
    cp -R "$AGY_COMMITTED/evidence" "$FIXTURE_ROOT/images/tools/agy/"
    write_agy_writer
    # claude: one committed OLD closure (pin, both evidence files and the release
    # key), plus the fixture's own writer entry point.
    local claude_committed
    claude_committed="$(claude_fixture "$FIXTURE_OLD_CLAUDE")/closure"
    mkdir -p "$FIXTURE_ROOT/images/tools/claude"
    cp "$claude_committed/pin.json" "$claude_committed/claude-code-release-key.asc" \
        "$FIXTURE_ROOT/images/tools/claude/"
    cp -R "$claude_committed/evidence" "$FIXTURE_ROOT/images/tools/claude/"
    rm -rf "$CASE/claude-committed"
    cp -R "$claude_committed" "$CASE/claude-committed"
    write_claude_writer
    cp "$FIXTURE_ROOT/images/standard/Dockerfile" "$CASE/original"
    # shellcheck disable=SC2016 # literal Dockerfile interpolation
    printf 'LABEL org.agent-vm.version.codex="${AGENT_VERSION_CODEX}"\n' \
        >>"$FIXTURE_ROOT/images/standard/Dockerfile"
    # shellcheck disable=SC2016 # literal Dockerfile interpolation
    printf 'LABEL org.agent-vm.version.agy="${AGENT_VERSION_AGY}"\n' \
        >>"$FIXTURE_ROOT/images/standard/Dockerfile"
    # shellcheck disable=SC2016 # literal Dockerfile interpolation
    printf 'LABEL org.agent-vm.version.claude="${AGENT_VERSION_CLAUDE}"\n' \
        >>"$FIXTURE_ROOT/images/standard/Dockerfile"
    cp "$FIXTURE_ROOT/images/standard/Dockerfile" "$CASE/original"
}

# The fixture repository's codex writer: four lines of `exec` forwarding to the
# real `script/dev/pin-codex.sh` with the two seams a fixture needs -- the served
# upstream tree, and (through `--cosign`, which the bumper passes) a fixture
# verifier. It also records the Dockerfile the staging step read, which is how the
# ordering claim in the happy path is checked on the bytes Codex actually saw.
write_codex_writer() {
    mkdir -p "$FIXTURE_ROOT/script/dev"
    cat >"$FIXTURE_ROOT/script/dev/pin-codex.sh" <<SH
#!/usr/bin/env bash
set -u
stage=
previous=
for argument in "\$@"; do
    if [ "\$previous" = --stage-dir ]; then stage=\$argument; fi
    previous=\$argument
done
status=0
bash $(printf '%q' "$REPO_ROOT/script/dev/pin-codex.sh") \
    --fixture-upstream $(printf '%q' "$CASE/codex-upstream") "\$@" || status=\$?
if [ -n "\${FIXTURE_CODEX_STAGE_SNAPSHOT:-}" ] && [ -n "\$stage" ] &&
    [ -f "\$stage/Dockerfile" ]; then
    cp "\$stage/Dockerfile" "\$FIXTURE_CODEX_STAGE_SNAPSHOT"
fi
exit "\$status"
SH
    chmod 0755 "$FIXTURE_ROOT/script/dev/pin-codex.sh"
}

# The fixture repository's agy writer, the same three lines of `exec` as the claude
# one: it forwards to the real `script/dev/pin-agy.sh` in the repository under test
# and adds the one seam a fixture needs, the served upstream tree. Nothing else is
# injected, because the writer is a compiled binary now (#182); its own `--check`,
# which the same forward passes, ignores the fixture tree.
write_agy_writer() {
    mkdir -p "$FIXTURE_ROOT/script/dev"
    {
        printf '#!/usr/bin/env bash\n'
        printf 'exec bash %q --fixture-upstream %q "$@"\n' \
            "$REPO_ROOT/script/dev/pin-agy.sh" \
            "$CASE/agy-upstream"
    } >"$FIXTURE_ROOT/script/dev/pin-agy.sh"
    chmod 0755 "$FIXTURE_ROOT/script/dev/pin-agy.sh"
}

# The upstream tree the writer fetches for the current case, laid out exactly as
# `--fixture-upstream` serves it (`https://host/path` from `<host>/<path>`), copied
# per case so one case can rewrite or delete one document. A bump case serves a
# NEWER release; the "already current" case serves the committed one.
write_codex_assets() { # $1 release, [$2 native body file]
    local release=$1 body=${2:-} dir="$CASE/codex-assets"
    SERVED_CODEX_RELEASE=$release
    rm -rf "$dir"
    if [ -z "$body" ]; then
        codex_native_body_file "$release" "$CASE/codex-native.sh"
        body="$CASE/codex-native.sh"
    fi
    bash "$REPO_ROOT/script/dev/avm-test.sh" write-installer-fixture --tool codex \
        --dir "$dir" --release "$release" --target x86_64-unknown-linux-musl \
        --native-script "$body" >/dev/null
    rm -rf "$CASE/codex-upstream"
    cp -R "$dir/upstream" "$CASE/codex-upstream"
}

# A verifier that reports the reviewed version and refuses the bundle, for the
# cases about a refusing signature.
write_refusing_cosign() { # $1 out file
    mkdir -p "$(dirname "$1")"
    cat >"$1" <<'SH'
#!/bin/sh
if [ "${1:-}" = version ]; then printf '{"gitVersion":"v2.4.1"}\n'; exit 0; fi
echo 'a forged signature' >&2
exit 1
SH
    chmod 0755 "$1"
}

new_case() {
    CASE="$TEST_ROOT/$1"
    mkdir -p "$CASE/home"
    STUB_CODEX="$DEFAULT_CODEX"
    STUB_OPENCODE="$DEFAULT_OPENCODE"
    STUB_CLAUDE="$FIXTURE_OLD_CLAUDE"
    STUB_COPILOT="$DEFAULT_COPILOT"
    unset STUB_ROLLBACK_FAIL STUB_CURL_FAIL STUB_NPM_FAIL GH_TOKEN GITHUB_ACTIONS GITHUB_OUTPUT STUB_CP_FAIL_DEST
    unset STUB_CODEX_TIME STUB_OPENCODE_TIME STUB_CLAUDE_TIME STUB_COPILOT_TIME
    : >"$CASE/log"
    : >"$CASE/stderr"
    SERVED_CODEX_RELEASE="$DEFAULT_CODEX_RELEASE"
    unset STUB_CODEX_STAGE_SNAPSHOT
    SERVED_AGY_RELEASE="$FIXTURE_OLD_AGY"
    SERVED_CLAUDE_RELEASE="$FIXTURE_OLD_CLAUDE"
    reset_fixture
    write_codex_assets "$SERVED_CODEX_RELEASE"
    write_agy_assets "$SERVED_AGY_RELEASE"
    serve_claude "$SERVED_CLAUDE_RELEASE"
    ARGS=(--write --repo-root "$FIXTURE_ROOT" --cosign "$STUB_BIN/cosign")
}

# The upstream tree the agy writer fetches for the current case, laid out exactly as
# `--fixture-upstream` serves it (`https://host/path` from `<host>/<path>`), copied
# per case so one case can delete one document. A bump case serves a NEWER release;
# the "already current" case serves the committed one.
#
# The owner fixture (`--write-fixture`) writes its document set flat: the two
# updater manifests, the GitHub release record and both archives. What is served
# here is the four canonical URLs the writer fetches, each at its own path, so the
# request that succeeds in this suite is the request a real run makes.
write_agy_assets() { # $1 = served version
    local version=$1 fixture dir
    SERVED_AGY_RELEASE=$version
    fixture="$(agy_fixture "$version")"
    dir="$CASE/agy-upstream"
    rm -rf "$dir"
    mkdir -p \
        "$dir/antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests" \
        "$dir/api.github.com/repos/google-antigravity/antigravity-cli/releases/tags" \
        "$dir/github.com/google-antigravity/antigravity-cli/releases/download/$version"
    cp "$fixture/assets/linux_amd64.json" "$fixture/assets/linux_arm64.json" \
        "$dir/antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/"
    cp "$fixture/assets/release.json" \
        "$dir/api.github.com/repos/google-antigravity/antigravity-cli/releases/tags/$version"
    cp "$fixture/assets/agy_cli_linux_x64.tar.gz" "$fixture/assets/agy_cli_linux_arm64.tar.gz" \
        "$dir/github.com/google-antigravity/antigravity-cli/releases/download/$version/"
    # The bumper reads the manifests through the stub curl; serving it the same
    # documents the writer will corroborate keeps the two in step.
    STUB_AGY_AMD64="$(cat "$fixture/assets/linux_amd64.json")"
    STUB_AGY_ARM64="$(cat "$fixture/assets/linux_arm64.json")"
}

# The upstream tree the writer fetches for the current case, laid out as
# `--fixture-upstream` serves it (`https://host/path` from `<host>/<path>`), copied
# per case so one case can rewrite or delete one file without touching the cached
# fixture.
serve_claude() { # $1 = served version
    local fixture
    SERVED_CLAUDE_RELEASE=$1
    fixture="$(claude_fixture "$1")"
    rm -rf "$CASE/claude-upstream"
    cp -R "$fixture/upstream" "$CASE/claude-upstream"
}

ARGS=()
# The scratch directory the bumper created, as it names it on stderr before the
# publication. Read, never guessed: the directory `mktemp` picks depends on the host's
# TMPDIR handling, and a control that checks a directory nobody created passes whether
# or not the code is right.
bumper_scratch() {
    sed -n 's/^pin-codex: owner scratch: \(.*\) (retained if the publication is undecided)$/\1/p' \
        "$CASE/stderr" | tail -1
}

run_agent_versions() {
    set +e
    RUN_OUTPUT="$(env -i \
        "PATH=$STUB_BIN:$JQ_DIR:$GO_DIR:/usr/bin:/bin" \
        "HOME=$CASE/home" \
        "TMPDIR=$CASE" \
        "STUB_ROLLBACK_FAIL=${STUB_ROLLBACK_FAIL:-}" \
        "REAL_CP=$REAL_CP" \
        "STUB_LOG=$CASE/log" \
        "STUB_CODEX=${STUB_CODEX-}" \
        "STUB_OPENCODE=${STUB_OPENCODE-}" \
        "STUB_CLAUDE=${STUB_CLAUDE-}" \
        "STUB_COPILOT=${STUB_COPILOT-}" \
        "STUB_CODEX_TIME=${STUB_CODEX_TIME-}" \
        "STUB_OPENCODE_TIME=${STUB_OPENCODE_TIME-}" \
        "STUB_CLAUDE_TIME=${STUB_CLAUDE_TIME-}" \
        "STUB_COPILOT_TIME=${STUB_COPILOT_TIME-}" \
        "STUB_AGY_AMD64=${STUB_AGY_AMD64-}" \
        "STUB_AGY_ARM64=${STUB_AGY_ARM64-}" \
        "STUB_CURL_FAIL=${STUB_CURL_FAIL-}" \
        "STUB_NPM_FAIL=${STUB_NPM_FAIL-}" \
        "STUB_CP_FAIL_DEST=${STUB_CP_FAIL_DEST-}" \
        "FIXTURE_CODEX_STAGE_SNAPSHOT=${STUB_CODEX_STAGE_SNAPSHOT-}" \
        "GOCACHE=$GOCACHE_DIR" \
        "GOMODCACHE=$GOMOD_CACHE" \
        "GH_TOKEN=${GH_TOKEN-}" \
        "GITHUB_ACTIONS=${GITHUB_ACTIONS-}" \
        "GITHUB_OUTPUT=${GITHUB_OUTPUT-}" \
        "$BASH_BIN" "$SCRIPT" ${ARGS[@]+"${ARGS[@]}"} 2>"$CASE/stderr")"
    RUN_STATUS=$?
    # The dsh layer is one reviewed pnpm project, so all four inputs plus the
    # base pin are frozen against a bump owned by other layers.
    for unchanged in images/pnpm/pin.json images/tools/dsh/package.json \
        images/tools/dsh/pnpm-lock.yaml images/tools/dsh/pnpm-workspace.yaml \
        images/tools/dsh/pnpm-inputs.sha256; do
        cmp -s "$REPO_ROOT/$unchanged" "$FIXTURE_ROOT/$unchanged" || fail "agent bump changed $unchanged"
    done
    RUN_STDERR="$(cat "$CASE/stderr")"
    RUN_COMBINED="$RUN_OUTPUT
$RUN_STDERR"
    set -e
}

# --- usage / argument handling: no network, no writes -----------------------

new_case help
ARGS=(--help)
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "--help must succeed: $RUN_STDERR"
assert_contains "$RUN_OUTPUT" "Usage:"
assert_log_empty
grep -q "^ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
    || fail "--help must not touch the Dockerfiles"

new_case no-args
ARGS=()
run_agent_versions
[[ $RUN_STATUS -eq 2 ]] || fail "no args must exit 2, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "Usage:"
assert_log_empty

new_case unknown-arg
ARGS=(--bogus)
run_agent_versions
[[ $RUN_STATUS -eq 2 ]] || fail "an unknown arg must exit 2, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "unknown argument: --bogus"
assert_log_empty

new_case unknown-after-write
ARGS=(--write --bogus)
run_agent_versions
[[ $RUN_STATUS -eq 2 ]] || fail "an unknown arg after --write must exit 2, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "unknown argument: --bogus"
assert_log_empty

new_case repo-root-without-write
ARGS=(--repo-root "$FIXTURE_ROOT")
run_agent_versions
[[ $RUN_STATUS -eq 2 ]] || fail "--repo-root without --write must exit 2, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "Usage:"
assert_log_empty

new_case missing-repo-root-dir
ARGS=(--write --repo-root "$CASE/nope")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "not a directory"
assert_log_empty

# --- GITHUB_ACTIONS refuses before any query or write -----------------------

new_case github-actions
GITHUB_ACTIONS=true
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "refusing to run under GitHub Actions"
assert_log_empty
grep -q "^ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
    || fail "a refused CI run must not touch the Dockerfiles"

# --- happy path: five staged exact ARG edits and both closures published ----

new_case happy
GITHUB_OUTPUT="$CASE/github_output"
# Every case starts from the committed agy release; a bump case selects a newer
# one, because a publication that changes nothing prints `unchanged`.
write_agy_assets "$DEFAULT_AGY_RELEASE"
# claude publishes in its own transaction before Codex. This case is about the
# three transactions, so it bumps claude too.
STUB_CLAUDE="$DEFAULT_CLAUDE"
serve_claude "$DEFAULT_CLAUDE"
# The codex fixture records the Dockerfile it staged, so the ordering claim is
# checked on the bytes Codex actually read.
STUB_CODEX_STAGE_SNAPSHOT="$CASE/codex-staged-dockerfile"
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "the happy path must succeed: $RUN_STDERR"
assert_contains "$RUN_OUTPUT" "agy ${FIXTURE_OLD_AGY} -> ${DEFAULT_AGY_RELEASE}"
assert_contains "$RUN_OUTPUT" "codex ${FIXTURE_OLD_CODEX} -> rust-v0.30.0"
assert_contains "$RUN_OUTPUT" "opencode ${FIXTURE_OLD_OPENCODE} -> v2.2.3"
assert_contains "$RUN_OUTPUT" "claude ${FIXTURE_OLD_CLAUDE} -> 1.0.100"
assert_contains "$RUN_OUTPUT" "copilot ${FIXTURE_OLD_COPILOT} -> 0.1.30"
assert_contains "$RUN_OUTPUT" "images/standard/Dockerfile"
assert_contains "$RUN_OUTPUT" "images/tools/agy/"
# agy was published in its own transaction, so the report says so instead of
# calling it a staged ARG edit.
assert_contains "$RUN_OUTPUT" "Published closures"
# agy moved, so the human-edited egress selection is named.
assert_contains "$RUN_OUTPUT" "selections.tsv"
# claude published in its own transaction, before Codex staged a Dockerfile copy:
# the staged file must already carry the released claude default.
assert_contains "$RUN_OUTPUT" "images/tools/claude/"
assert_contains "$RUN_OUTPUT" "Next: set claude ${DEFAULT_CLAUDE} in script/test/fixtures/installer-egress/selections.tsv"
grep -q "^ARG AGENT_VERSION_CLAUDE=${DEFAULT_CLAUDE}\$" "$STUB_CODEX_STAGE_SNAPSHOT" ||
    fail "the Codex staging step read a Dockerfile without the published claude ARG: $(grep '^ARG AGENT_VERSION_CLAUDE=' "$STUB_CODEX_STAGE_SNAPSHOT")"
grep -q "^ARG AGENT_VERSION_CLAUDE=${DEFAULT_CLAUDE}\$" "$FIXTURE_ROOT/images/standard/Dockerfile" ||
    fail "the published Dockerfile does not carry the claude ARG: $(cat "$FIXTURE_ROOT/images/standard/Dockerfile")"
# The old interface's machine-adoptable `tool=version` lines are gone.
assert_not_contains "$RUN_OUTPUT" "codex="
assert_not_contains "$RUN_OUTPUT" "opencode="
# The write tool never emits GITHUB_OUTPUT.
[[ ! -e "$GITHUB_OUTPUT" ]] || fail "GITHUB_OUTPUT must not be written: $(cat "$GITHUB_OUTPUT")"

assert_arg_rewritten() { # $1 = tool, $2 = new value
    local file="$FIXTURE_ROOT/images/standard/Dockerfile" count
    count="$(count_lines "^ARG AGENT_VERSION_$(printf '%s' "$1" | tr '[:lower:]' '[:upper:]')=$2\$" "$file")"
    [[ "$count" == 1 ]] || fail "$1: expected exactly one exact ARG line, found $count in $(cat "$file")"
}

# All four fixture Dockerfiles must still carry their original ARG default: a
# rejected fetched response must never stage a partial write.
assert_codex_unchanged() { # the committed closure plus the Dockerfile
    local relative
    for relative in images/tools/codex/pin.json \
        images/tools/codex/evidence/release.json \
        images/tools/codex/evidence/codex-package_SHA256SUMS \
        images/tools/codex/evidence/codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore \
        images/tools/codex/evidence/codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore; do
        cmp -s "$CASE/codex-committed/source/${relative#images/tools/codex/}" \
            "$FIXTURE_ROOT/$relative" ||
            fail "a refused run changed $relative"
    done
}

assert_all_args_unchanged() {
    grep -q "^ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
        || fail "codex Dockerfile changed on rejection: $(cat "$FIXTURE_ROOT/images/standard/Dockerfile")"
    grep -q "^ARG AGENT_VERSION_OPENCODE=${FIXTURE_OLD_OPENCODE}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
        || fail "opencode Dockerfile changed on rejection"
    grep -q "^ARG AGENT_VERSION_CLAUDE=${FIXTURE_OLD_CLAUDE}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
        || fail "claude Dockerfile changed on rejection"
    grep -q "^ARG AGENT_VERSION_COPILOT=${FIXTURE_OLD_COPILOT}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
        || fail "copilot Dockerfile changed on rejection"
    assert_agy_unchanged
    assert_claude_unchanged
}

# The committed claude closure and its ARG default: a refused run must leave both
# exactly as they were.
assert_claude_unchanged() {
    local relative
    for relative in pin.json evidence/manifest.json evidence/manifest.json.sig \
        claude-code-release-key.asc; do
        cmp -s "$CASE/claude-committed/$relative" \
            "$FIXTURE_ROOT/images/tools/claude/$relative" ||
            fail "a refused run changed images/tools/claude/$relative"
    done
    grep -q "^ARG AGENT_VERSION_CLAUDE=${FIXTURE_OLD_CLAUDE}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
        || fail "a refused run changed the claude ARG"
}

# The committed agy closure and its ARG default: a refused run must leave both
# exactly as they were. The agy transaction publishes first, so this is what
# proves a refusal happened before it rather than after.
assert_agy_unchanged() {
    local relative
    for relative in pin.json evidence/release.json evidence/manifest-linux-amd64.json \
        evidence/manifest-linux-arm64.json; do
        cmp -s "$AGY_COMMITTED/$relative" "$FIXTURE_ROOT/images/tools/agy/$relative" ||
            fail "a refused run changed images/tools/agy/$relative"
    done
    grep -q "^ARG AGENT_VERSION_AGY=${FIXTURE_OLD_AGY}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
        || fail "a refused run changed the agy ARG"
}

# The agy closure a published release must leave behind: the same bytes the owner
# fixture published, file for file.
assert_agy_published() { # $1 = released version
    local relative fixture
    fixture="$(agy_fixture "$1")/source/images/tools/agy"
    for relative in pin.json evidence/release.json evidence/manifest-linux-amd64.json \
        evidence/manifest-linux-arm64.json; do
        cmp -s "$fixture/$relative" "$FIXTURE_ROOT/images/tools/agy/$relative" ||
            fail "the published agy closure differs from the reviewed $1 bytes: $relative"
    done
}
assert_arg_rewritten codex rust-v0.30.0
# One transaction published the pin, its four evidence files and the Dockerfile.
python3 "$REPO_ROOT/script/test/fixtures/installer-egress/codex-pin-release.py" \
    --digests "$CASE/codex-assets/source/pin.json" >"$CASE/pin-expected"
python3 "$REPO_ROOT/script/test/fixtures/installer-egress/codex-pin-release.py" \
    --digests "$FIXTURE_ROOT/images/tools/codex/pin.json" >"$CASE/pin-published"
cmp -s "$CASE/pin-expected" "$CASE/pin-published" ||
    fail 'the published codex pin does not carry the staged identities'
for evidence in release.json codex-package_SHA256SUMS \
    codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore \
    codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore; do
    cmp -s "$CASE/codex-assets/source/evidence/$evidence" \
        "$FIXTURE_ROOT/images/tools/codex/evidence/$evidence" ||
        fail "the codex evidence $evidence was not published"
done
assert_arg_rewritten opencode v2.2.3
assert_arg_rewritten claude 1.0.100
assert_arg_rewritten copilot 0.1.30
assert_arg_rewritten agy "$DEFAULT_AGY_RELEASE"
assert_not_contains "$(cat "$FIXTURE_ROOT/images/standard/Dockerfile")" "$FIXTURE_OLD_CODEX"
assert_agy_published "$DEFAULT_AGY_RELEASE"
# Ordering: the Dockerfile Codex staged already carried the released agy ARG, so
# agy published before Codex read the file rather than alongside it.
[[ -f "$CASE/codex-staged-dockerfile" ]] || fail 'the codex staging input was not recorded'
grep -q "^ARG AGENT_VERSION_AGY=${DEFAULT_AGY_RELEASE}$" "$CASE/codex-staged-dockerfile" ||
    fail "the Dockerfile Codex staged did not carry the released agy ARG: $(cat "$CASE/codex-staged-dockerfile")"
grep -q "^ARG AGENT_VERSION_AGY=${FIXTURE_OLD_AGY}$" "$CASE/original" ||
    fail 'the fixture did not start from the older agy release'
echo '  ok: agy published before the Codex staging step read the Dockerfile'
# A decided outcome is the only case in which the bumper deletes its own scratch: the
# publisher retains material on 3 and 128+N, and the bumper's `publisher_retained` keeps
# the scratch for exactly those (the signalled case at the end of the suite is that
# control's positive half). A successful bump leaves nothing behind.
#
# The directory is read from the line the bumper prints before the publication, not
# guessed from `$CASE`: macOS `mktemp` ignores TMPDIR and Linux honours it, so "a `tmp.*`
# entry under $CASE" is a real path on one host and a directory that never existed on the
# other — a green check over the wrong thing.
scratch="$(bumper_scratch)"
[[ -n "$scratch" ]] || fail 'the bumper named no scratch on its successful path'
[[ ! -e "$scratch" ]] || fail "a decided bump left the bumper scratch behind: $scratch"
echo '  ok: a decided bump discards the bumper scratch'

# --- the authentication token never appears in diagnostics ------------------

new_case token-not-printed
GH_TOKEN=secret-token
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "the authenticated path must succeed: $RUN_STDERR"
assert_not_contains "$RUN_COMBINED" "secret-token"
assert_contains "$(cat "$CASE/log")" "Authorization: Bearer secret-token"

# --- already-current defaults are a clean no-op -----------------------------

new_case already-current
STUB_CODEX='{"tag_name":"rust-v0.29.9"}'
STUB_OPENCODE='2.2.2'
STUB_CLAUDE='1.0.99'
STUB_COPILOT='0.1.29'
SERVED_CODEX_RELEASE="$FIXTURE_OLD_CODEX"
write_codex_assets "$SERVED_CODEX_RELEASE"
serve_claude "$FIXTURE_OLD_CLAUDE"
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "a no-op run must succeed: $RUN_STDERR"
assert_contains "$RUN_OUTPUT" "already current"
assert_contains "$RUN_OUTPUT" "all three closures were still verified"
# agy did not move, so it is not reported as a bump, its directory is not listed
# as changed, and the human-edited egress selection is not mentioned.
assert_not_contains "$RUN_OUTPUT" "agy ${FIXTURE_OLD_AGY} ->"
assert_not_contains "$RUN_OUTPUT" "claude ${FIXTURE_OLD_CLAUDE} ->"
assert_not_contains "$RUN_OUTPUT" "Published closures"
assert_not_contains "$RUN_OUTPUT" "images/tools/agy/"
assert_not_contains "$RUN_OUTPUT" "images/tools/claude/"
assert_not_contains "$RUN_OUTPUT" "selections.tsv"

grep -q "^ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
    || fail "a no-op run must not touch the Dockerfiles"
# The no-op is byte-identical, not merely quiet: the agy closure the writer
# recomputed is the committed one, file for file.
assert_agy_unchanged

# --- release cooldown: a same-day release is not adopted -------------------
# The channel still resolves its current release (GitHub for codex, npm's
# `latest` for copilot); the selected version is the newest one at or below it
# that npm has published for at least AGENT_VM_RELEASE_COOLDOWN_DAYS. A channel
# whose whole history is too fresh fails instead of adopting it.

new_case codex-cooldown
STUB_CODEX_TIME="$(jq -cn --arg old "$(iso_ago 20)" --arg fresh "$(iso_ago 0 1)" \
    '{ "0.29.9": $old, "0.30.0": $fresh }')"
# The writer is asked for the cooled selection, so its served release is the
# committed one; the fresh 0.30.0 exists upstream but must not be selected.
SERVED_CODEX_RELEASE="$FIXTURE_OLD_CODEX"
write_codex_assets "$SERVED_CODEX_RELEASE"
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "a cooled run must succeed: $RUN_STDERR"
assert_not_contains "$RUN_OUTPUT" "rust-v0.30.0"
grep -q "^ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
    || fail "a fresh codex release must not be pinned"

new_case copilot-cooldown
STUB_COPILOT='1.0.2'
STUB_COPILOT_TIME="$(jq -cn --arg old "$(iso_ago 20)" --arg fresh "$(iso_ago 0 1)" \
    '{ "1.0.1": $old, "1.0.2": $fresh }')"
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "a cooled run must succeed: $RUN_STDERR"
assert_contains "$RUN_OUTPUT" "copilot ${FIXTURE_OLD_COPILOT} -> 1.0.1"
assert_not_contains "$RUN_OUTPUT" "copilot ${FIXTURE_OLD_COPILOT} -> 1.0.2"
assert_arg_rewritten copilot 1.0.1

new_case cooldown-no-eligible-release
STUB_OPENCODE_TIME="$(jq -cn --arg fresh "$(iso_ago 0 1)" '{ "2.2.3": $fresh }')"
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "no @opencode/cli release at or below 2.2.3 is at least 7 days old"
assert_all_args_unchanged

# --- HTTP-200-but-garbage / malformed values, per tool ----------------------

new_case codex-null
STUB_CODEX='{"tag_name":null}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version empty/null"

new_case codex-empty-string
STUB_CODEX='{"tag_name":""}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version empty/null"

new_case codex-html
STUB_CODEX='<html><body>error</body></html>'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version lookup failed"

new_case codex-multiline
STUB_CODEX='{"tag_name":"rust-v1.0.0\nrust-v1.0.1"}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version has unexpected characters"

new_case codex-metachar
STUB_CODEX='{"tag_name":"v1.2.3; rm -rf /"}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version has unexpected characters"

new_case codex-no-prefix
STUB_CODEX='{"tag_name":"1.2.3"}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex tag is not rust-v<semver>: '1.2.3'"

new_case codex-bad-semver
STUB_CODEX='{"tag_name":"rust-v1.2"}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version is not exact semver: 'rust-v1.2'"

new_case opencode-null
STUB_OPENCODE='null'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "opencode version empty/null"

new_case opencode-empty
STUB_OPENCODE=''
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "opencode version empty/null"

new_case opencode-no-prefix
STUB_OPENCODE='v2.2.3'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "opencode version is not exact semver"

for bad in '1.2.3' '3.0.0' '2.2' '^2.2.3' '2.2.3 ' '2.2.3
2.2.4'; do
    new_case "opencode-bad-$(printf '%s' "$bad" | tr -c 'A-Za-z0-9' '_')"
    STUB_OPENCODE="$bad"
    run_agent_versions
    assert_status_fail
    assert_all_args_unchanged
done

new_case claude-empty
STUB_CLAUDE=''
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version empty/null"

new_case claude-null
STUB_CLAUDE='null'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version empty/null"

new_case claude-html
STUB_CLAUDE='<html>'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version has unexpected characters"

new_case claude-whitespace
STUB_CLAUDE='1.2.3 '
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version has unexpected characters"

new_case claude-leading-zero
STUB_CLAUDE='01.2.3'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version is not exact semver: '01.2.3'"

new_case claude-bare-major-minor
STUB_CLAUDE='1.2'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version is not exact semver: '1.2'"

new_case copilot-empty
STUB_COPILOT=''
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "copilot version empty/null"

new_case copilot-garbage
STUB_COPILOT='not-a-version'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "copilot version is not exact semver: 'not-a-version'"

new_case copilot-metachar
# shellcheck disable=SC2016  # the literal `$(...)` is exactly the metachar input under test
STUB_COPILOT='1.2.3$(reboot)'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "copilot version has unexpected characters"

# --- canonical grammar: empty and leading-zero pre-release/build ids --------
# Each response below was accepted by the old `[0-9A-Za-z.-]+` body and would
# have been staged into the Dockerfile, where the owning installer rejects it.
# The binder must refuse it before any staging (review E1).

new_case claude-prerelease-leading-zero
STUB_CLAUDE='1.2.3-01'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version is not exact semver: '1.2.3-01'"
assert_all_args_unchanged

new_case claude-prerelease-empty-id
STUB_CLAUDE='1.2.3-a..b'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version is not exact semver: '1.2.3-a..b'"
assert_all_args_unchanged

new_case claude-prerelease-trailing-dot
STUB_CLAUDE='1.2.3-a.'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version is not exact semver: '1.2.3-a.'"
assert_all_args_unchanged

new_case claude-build-not-supported
# The claude owning hook has no `+build` alternative; the bumper must be no
# more permissive than the hook, so an empty or any build id is refused here.
STUB_CLAUDE='1.2.3+..'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "claude version is not exact semver: '1.2.3+..'"
assert_all_args_unchanged

new_case copilot-build-empty-id
STUB_COPILOT='1.2.3+..'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "copilot version is not exact semver: '1.2.3+..'"
assert_all_args_unchanged

new_case copilot-build-leading-dot
STUB_COPILOT='1.2.3+.b'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "copilot version is not exact semver: '1.2.3+.b'"
assert_all_args_unchanged

new_case opencode-prerelease-leading-zero
STUB_OPENCODE='2.2.3-01'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "opencode version is not exact semver: '2.2.3-01'"
assert_all_args_unchanged

new_case codex-prerelease-leading-zero
STUB_CODEX='{"tag_name":"rust-v1.2.3-alpha.01"}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version is not exact semver: 'rust-v1.2.3-alpha.01'"
assert_all_args_unchanged

new_case codex-unsupported-prerelease
# codex's owning hook accepts only its alpha/beta subset, so a generic
# pre-release spelling must be refused at the bumper instead of staged.
STUB_CODEX='{"tag_name":"rust-v1.2.3-rc.1"}'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version is not exact semver: 'rust-v1.2.3-rc.1'"
assert_all_args_unchanged

# --- canonical grammar: accepted ids are still staged (controls) ------------

new_case canonical-prerelease-build-accepted
STUB_CODEX='{"tag_name":"rust-v1.2.3-alpha.1.2"}'
STUB_OPENCODE='2.2.3-rc.1+build.01'
STUB_CLAUDE='1.2.3-rc.1'
STUB_COPILOT='1.2.3+build.01'
SERVED_CODEX_RELEASE='rust-v1.2.3-alpha.1.2'
write_codex_assets "$SERVED_CODEX_RELEASE"
serve_claude '1.2.3-rc.1'
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "canonical version ids must be accepted: $RUN_STDERR"
assert_arg_rewritten codex rust-v1.2.3-alpha.1.2
assert_arg_rewritten opencode v2.2.3-rc.1+build.01
assert_arg_rewritten claude 1.2.3-rc.1
assert_arg_rewritten copilot 1.2.3+build.01

# --- lookup failures are hard and never partial-write -----------------------

new_case curl-fail
STUB_CURL_FAIL=1
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "codex version lookup failed"
grep -q "^ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}$" "$FIXTURE_ROOT/images/standard/Dockerfile" \
    || fail "a failed lookup must not touch the Dockerfiles"

new_case npm-fail
STUB_NPM_FAIL=1
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "opencode version lookup failed"

# --- agy: the updater manifest is the only release feed ---------------------
#
# Google's per-architecture manifests are agy's whole version source. The happy
# path above already ran them; these cases pin down what the bumper does with a
# document it will not act on, and that nothing is written when it refuses.

# The same manifest document on both architectures.
agy_manifest_both() { # $1 = the raw JSON value of `version`
    STUB_AGY_AMD64="$(printf '{"version":%s}' "$1")"
    STUB_AGY_ARM64="$STUB_AGY_AMD64"
}

new_case agy-manifest-is-the-feed
write_agy_assets "$DEFAULT_AGY_RELEASE"
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "the agy happy path must succeed: $RUN_STDERR"
assert_contains "$(cat "$CASE/log")" '/manifests/linux_amd64.json'
assert_contains "$(cat "$CASE/log")" '/manifests/linux_arm64.json'
assert_contains "$(cat "$CASE/log")" '/releases/latest'

new_case agy-manifests-disagree
# The two documents are compared on their version only: that is the field they
# share, and a disagreement means there is no single release to pin.
STUB_AGY_ARM64="$(printf '{"version":"%s"}' "$DEFAULT_AGY_RELEASE")"
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy manifests disagree: amd64 names '${FIXTURE_OLD_AGY}', arm64 names '${DEFAULT_AGY_RELEASE}'"
assert_all_args_unchanged

new_case agy-manifest-garbage
STUB_AGY_AMD64='<html><body>error</body></html>'
STUB_AGY_ARM64='<html><body>error</body></html>'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy version lookup failed"
assert_all_args_unchanged

new_case agy-manifest-null
# Both documents must carry the same refused value: a disagreement is reported
# before anything reads the version itself.
agy_manifest_both null
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy version empty/null"
assert_all_args_unchanged

new_case agy-manifest-empty
STUB_AGY_AMD64=''
STUB_AGY_ARM64=''
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy version empty/null"
assert_all_args_unchanged

new_case agy-manifest-multiline
# Two JSON documents on the stream: jq prints both values, so the bumper sees a
# version with a newline in it rather than one value.
STUB_AGY_AMD64="$(printf '{"version":"1.4.11"}\n{"version":"1.4.12"}')"
STUB_AGY_ARM64="$STUB_AGY_AMD64"
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy version has unexpected characters"
assert_all_args_unchanged

new_case agy-manifest-v-prefix
# The pin and the installer accept `X.Y.Z` only, so the bumper must not stage a
# `v`-prefixed value the owning hook would refuse.
agy_manifest_both '"v1.4.11"'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy version is not exact semver: 'v1.4.11'"
assert_all_args_unchanged

new_case agy-manifest-prerelease
agy_manifest_both '"1.4.11-rc.1"'
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "agy version is not exact semver: '1.4.11-rc.1'"
assert_all_args_unchanged

# --- Dockerfile guards: missing, duplicate and unwritable -------------------

new_case duplicate-arg
write_dockerfile codex "ARG AGENT_VERSION_CODEX=${FIXTURE_OLD_CODEX}" "ARG AGENT_VERSION_CODEX=rust-v0.1.0"
run_agent_versions
assert_status_fail
# shellcheck disable=SC2016  # the backticks are the message text under test
assert_contains "$RUN_COMBINED" 'exactly one `ARG AGENT_VERSION_CODEX=`'
assert_contains "$RUN_COMBINED" "found 2"

new_case missing-arg
write_dockerfile codex "LABEL org.example=1"
run_agent_versions
assert_status_fail
# shellcheck disable=SC2016  # the backticks are the message text under test
assert_contains "$RUN_COMBINED" 'exactly one `ARG AGENT_VERSION_CODEX=`'
assert_contains "$RUN_COMBINED" "found 0"

new_case missing-dockerfile
rm -f "$FIXTURE_ROOT/images/standard/Dockerfile"
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" "missing Dockerfile"

# --- closure destinations: a refused run changes nothing ------------------
#
# The publication faults themselves (a partial write, the six signal windows, a
# refused restore, an unwritable recovery record) are `internal/publication`'s own
# Go tests. What is checked here is the bumper's side: a run that refuses before
# publishing leaves every destination byte- and mode-identical.

EVIDENCE_BUNDLE='codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore'

# The read is done here and its status checked here: with the read inside the
# comparison's own `$( )`, two unreadable paths compare as '' = '' and pass.
require_same_mode() { # $1, $2 = paths, $3 = what a difference means
    local left right
    left=$(file_mode "$1") || fail "cannot read the mode of $1"
    right=$(file_mode "$2") || fail "cannot read the mode of $2"
    [ "$left" = "$right" ] || fail "$3 ($left vs $right)"
}

copy_mode() { # $1 = path to read the mode from, $2 = path that must carry it
    local mode
    mode=$(file_mode "$1") || fail "cannot read the mode of $1"
    chmod "$mode" "$2"
}

# The helper's own control, including the failure that broke the suite: a stat
# that prints a filesystem block for `-f` and THEN fails must contribute nothing
# to the mode. Each dialect is forced through the stub, so every control runs on
# every host instead of only where that stat ships.
file_mode_self_check() {
    local dir="$TEST_ROOT/file-mode" real_stat shape mode
    rm -rf "$dir"
    mkdir -p "$dir/bin"
    real_stat="$(command -v stat)"
    : >"$dir/probe"
    chmod 0640 "$dir/probe"

    mode=$(file_mode "$dir/probe") || fail 'file_mode cannot read a readable path'
    [ "$mode" = 640 ] || fail "file_mode returned '$mode', expected 640"
    [ "$(printf '%s\n' "$mode" | grep -c .)" = 1 ] ||
        fail "file_mode returned a multi-line mode: '$mode'"
    cp "$dir/probe" "$dir/copy"
    chmod "$mode" "$dir/copy" || fail "file_mode returned a mode chmod rejects: '$mode'"
    echo '  ok: file_mode returns one octal mode that chmod accepts'

    for shape in bsd gnu; do
        install_file_mode_stat_shim "$dir/bin/$shape"
        mode=$(REAL_STAT="$real_stat" FILE_MODE_STAT_SHAPE="$shape" \
            PATH="$dir/bin/$shape:$PATH" file_mode "$dir/probe") ||
            fail "file_mode cannot read a mode through the $shape stat dialect"
        case "$mode" in
            [0-7][0-7][0-7] | [0-7][0-7][0-7][0-7]) ;;
            *) fail "the $shape stat dialect produced a contaminated mode: '$mode'" ;;
        esac
        [ "$mode" = 640 ] || fail "file_mode returned '$mode' through the $shape stat dialect"
        echo "  ok: file_mode reads the mode through the $shape stat dialect"
    done

    # A failed read is a status the caller checks, never an empty mode.
    install_file_mode_stat_shim "$dir/bin/none"
    if mode=$(REAL_STAT="$real_stat" FILE_MODE_STAT_SHAPE=none \
        PATH="$dir/bin/none:$PATH" file_mode "$dir/probe"); then
        fail 'file_mode reported success when neither stat dialect works'
    fi
    [ -z "$mode" ] || fail "file_mode printed '$mode' while failing"
    echo '  ok: file_mode reports a failed read as a status, not as an empty mode'

    if (require_same_mode "$dir/absent-a" "$dir/absent-b" 'unreadable') >/dev/null 2>"$dir/err"; then
        fail 'require_same_mode accepted two unreadable paths'
    fi
    grep -q 'cannot read the mode of' "$dir/err" ||
        fail 'require_same_mode failed without naming the path it could not read'
    echo '  ok: require_same_mode fails the case instead of comparing two empty modes'
}

file_mode_self_check

codex_snapshot() { # $1 = directory
    mkdir -p "$1"
    local relative name
    for relative in images/standard/Dockerfile images/tools/codex/pin.json \
        images/tools/codex/evidence/release.json \
        images/tools/codex/evidence/codex-package_SHA256SUMS \
        "images/tools/codex/evidence/$EVIDENCE_BUNDLE" \
        images/tools/codex/evidence/codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore \
        images/tools/codex/evidence/codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore; do
        name="$(printf '%s' "$relative" | tr '/' '_')"
        cp "$FIXTURE_ROOT/$relative" "$1/$name"
        copy_mode "$FIXTURE_ROOT/$relative" "$1/$name"
    done
}

# Bytes AND modes: a rollback that restores the bytes through a different mode has
# changed the repository.
codex_compare_snapshot() { # $1 directory, $2 label
    local relative name
    for relative in images/standard/Dockerfile images/tools/codex/pin.json \
        images/tools/codex/evidence/release.json \
        images/tools/codex/evidence/codex-package_SHA256SUMS \
        "images/tools/codex/evidence/$EVIDENCE_BUNDLE" \
        images/tools/codex/evidence/codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore \
        images/tools/codex/evidence/codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore; do
        name="$(printf '%s' "$relative" | tr '/' '_')"
        cmp -s "$1/$name" "$FIXTURE_ROOT/$relative" ||
            fail "$2: $relative does not match the pre-publication snapshot"
        require_same_mode "$1/$name" "$FIXTURE_ROOT/$relative" "$2: $relative mode changed"
    done
}

# --- pin-side refusals never begin a publication --------------------------

new_case second-arch-fails-no-writes
codex_snapshot "$CASE/snapshot"
# Refuse the second architecture's payload: the staging step fails before any
# publication, so every committed byte survives. The writer fetches the release
# from the served tree, so the missing document is removed there.
rm -f "$CASE/codex-upstream/github.com/openai/codex/releases/download/$SERVED_CODEX_RELEASE/codex-package-aarch64-unknown-linux-musl.tar.gz"
run_agent_versions
assert_status_fail
codex_compare_snapshot "$CASE/snapshot" 'second architecture failure'
assert_not_contains "$RUN_OUTPUT" 'Staged version bumps:'
echo '  ok: a failing second architecture writes nothing'

new_case signature-fails-no-writes
codex_snapshot "$CASE/snapshot"
# The verifier the bumper passes is the fixture cosign: this one reports the
# reviewed version and refuses the bundle, which is the whole "cosign refused"
# path without the host tool.
write_refusing_cosign "$CASE/cosign-refusing"
ARGS=(--write --repo-root "$FIXTURE_ROOT" --cosign "$CASE/cosign-refusing")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'cosign refused'
codex_compare_snapshot "$CASE/snapshot" 'signature failure'
assert_not_contains "$RUN_OUTPUT" 'Staged version bumps:'
echo '  ok: a refusing signature verifier writes nothing'

new_case same-version-evidence-checked
# The upstream tag resolves to the version already pinned, but the served bytes
# are a DIFFERENT valid package: the closure must be validated and the rewrite
# refused, never re-pinned. The served tree is served under the committed
# release, so nothing about the version can be the reason for the refusal.
codex_snapshot "$CASE/snapshot"
STUB_CODEX="{\"tag_name\":\"$FIXTURE_OLD_CODEX\"}"
printf '\n# rewritten upstream\n' >>"$CASE/codex-native-rewritten.sh"
write_codex_assets "$FIXTURE_OLD_CODEX" "$CASE/codex-native-rewritten.sh"
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'changed for the already-pinned'
codex_compare_snapshot "$CASE/snapshot" 'same-release rewrite'
echo '  ok: a same-release rewrite is refused and never re-pinned'

# --- agy's own transaction: ordering, independence and destinations --------

# The five destinations one agy publication replaces, relative to the repository
# root: the closure, its three evidence files and the Dockerfile carrying the ARG.
AGY_DESTINATIONS=(
    images/tools/agy/pin.json
    images/standard/Dockerfile
    images/tools/agy/evidence/release.json
    images/tools/agy/evidence/manifest-linux-amd64.json
    images/tools/agy/evidence/manifest-linux-arm64.json
)

# One file per agy closure destination, with its bytes AND its mode: a rollback
# that restores bytes through a different mode has still changed the repository.
agy_snapshot() { # $1 = directory
    mkdir -p "$1"
    local destination name
    for destination in "${AGY_DESTINATIONS[@]}"; do
        name="$(printf '%s' "$destination" | tr '/' '_')"
        cp "$FIXTURE_ROOT/$destination" "$1/$name"
        copy_mode "$FIXTURE_ROOT/$destination" "$1/$name"
    done
}

agy_compare_snapshot() { # $1 directory, $2 label
    local destination name
    for destination in "${AGY_DESTINATIONS[@]}"; do
        name="$(printf '%s' "$destination" | tr '/' '_')"
        cmp -s "$1/$name" "$FIXTURE_ROOT/$destination" ||
            fail "$2: $destination does not match the pre-publication snapshot"
        require_same_mode "$1/$name" "$FIXTURE_ROOT/$destination" "$2: $destination mode changed"
    done
}

new_case agy-published-then-codex-staging-fails
# The other half of the same contract: Codex staging can fail (a refusing
# signature verifier) after agy has published, and the exit must still name the
# agy bump and the selections.tsv edit.
write_agy_assets "$DEFAULT_AGY_RELEASE"
agy_snapshot "$CASE/agy-snapshot"
write_refusing_cosign "$CASE/cosign-refusing"
ARGS=(--write --repo-root "$FIXTURE_ROOT" --cosign "$CASE/cosign-refusing")
run_agent_versions
assert_status_fail
assert_contains "$RUN_STDERR" 'cosign refused'
assert_contains "$RUN_STDERR" "agy ${FIXTURE_OLD_AGY} -> ${DEFAULT_AGY_RELEASE} was already published (its own transaction); codex was not"
assert_contains "$RUN_STDERR" "selections.tsv"
assert_agy_published "$DEFAULT_AGY_RELEASE"
assert_codex_unchanged
echo '  ok: a failed Codex staging names the already-published agy bump and the egress edit'

# An undecided agy publication (status 3, both directories retained, the Codex
# transaction never started) needs a fault injected inside the writer's own
# transaction. The writer is a compiled binary now, so those cases live where the
# transaction and the writer's scratch are: `TestIncompleteRecoveryExitsThreeAndRetainsTheRecord`
# and `TestReplacementKeepsTheDestinationsMode` in
# internal/publication/publish_test.go, the six signal windows in
# internal/publication/windows_test.go, and
# `TestRefreshLeavesTheOwnerScratchToThePublisher` in internal/agywriter for what
# the retained owner scratch holds. This is the same split #181 made for Codex.
#
# What is NOT covered here any more: the bumper's mapping of status 3 to "agy
# publication is undecided", because there is no seam to make a compiled writer
# return 3. That mapping is unchanged code and is read, not driven. What stops the
# run before Codex is still covered, through status 1:
# `agy-writer-failure-writes-nothing` below.

new_case agy-writer-failure-writes-nothing
# The agy transaction is the first thing that can write, and its failure leaves the
# whole fixture repository untouched: no closure byte, no ARG, no staging. The
# GitHub release record is served from the per-case tree, so a real fetch failure
# needs no seam: removing that one document makes the writer's own fetch refuse.
write_agy_assets "$DEFAULT_AGY_RELEASE"
agy_snapshot "$CASE/agy-snapshot"
STUB_CODEX_STAGE_SNAPSHOT="$CASE/codex-staged-dockerfile"
rm -f "$CASE/agy-upstream/api.github.com/repos/google-antigravity/antigravity-cli/releases/tags/$SERVED_AGY_RELEASE"
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'cannot fetch'
assert_not_contains "$RUN_OUTPUT" 'Staged version bumps:'
[[ ! -e "$CASE/codex-staged-dockerfile" ]] || fail 'Codex was staged after an agy refusal'
agy_compare_snapshot "$CASE/agy-snapshot" 'agy fetch failure'
assert_codex_unchanged
echo '  ok: an agy fetch failure writes nothing and never reaches the Codex stage'

# --- claude: its own transaction, between agy and Codex --------------------

# The claude closure as the repository holds it, flattened so a pre-run snapshot
# can be compared byte for byte afterwards.
claude_snapshot() { # $1 = directory
    local relative name
    mkdir -p "$1"
    for relative in images/tools/claude/pin.json \
        images/tools/claude/evidence/manifest.json \
        images/tools/claude/evidence/manifest.json.sig \
        images/tools/claude/claude-code-release-key.asc; do
        name="$(printf '%s' "$relative" | tr '/' '_')"
        cp "$FIXTURE_ROOT/$relative" "$1/$name"
    done
}

claude_compare_snapshot() { # $1 directory, $2 label
    local relative name
    for relative in images/tools/claude/pin.json \
        images/tools/claude/evidence/manifest.json \
        images/tools/claude/evidence/manifest.json.sig \
        images/tools/claude/claude-code-release-key.asc; do
        name="$(printf '%s' "$relative" | tr '/' '_')"
        cmp -s "$1/$name" "$FIXTURE_ROOT/$relative" ||
            fail "$2: $relative does not match the pre-publication snapshot"
        require_same_mode "$1/$name" "$FIXTURE_ROOT/$relative" "$2: $relative mode changed"
    done
}

new_case claude-writer-fails-after-agy
# The agy transaction published and claude then refused: agy and claude are named,
# Codex never starts, and no claude byte moved.
write_agy_assets "$DEFAULT_AGY_RELEASE"
agy_snapshot "$CASE/agy-snapshot"
claude_snapshot "$CASE/claude-snapshot"
STUB_CLAUDE="$DEFAULT_CLAUDE"
serve_claude "$DEFAULT_CLAUDE"
# The served tree is the whole upstream: an executable that is not there is a 404
# from the real fetch path, with no adapter involved.
CLAUDE_MISSING_URL="https://downloads.claude.ai/claude-code-releases/${DEFAULT_CLAUDE}/linux-arm64/claude"
rm "$CASE/claude-upstream/downloads.claude.ai/claude-code-releases/${DEFAULT_CLAUDE}/linux-arm64/claude"
STUB_CODEX_STAGE_SNAPSHOT="$CASE/codex-staged-dockerfile"
run_agent_versions
[[ $RUN_STATUS -eq 1 ]] || fail "a failed claude publication must exit 1, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "$CLAUDE_MISSING_URL"
assert_contains "$RUN_STDERR" "agy ${FIXTURE_OLD_AGY} -> ${DEFAULT_AGY_RELEASE} was already published (its own transaction); claude was not"
assert_contains "$RUN_STDERR" "Next: set agy ${DEFAULT_AGY_RELEASE}"
assert_not_contains "$RUN_OUTPUT" 'Staged version bumps:'
[[ ! -e "$CASE/codex-staged-dockerfile" ]] ||
    fail 'the Codex transaction started after a claude refusal'
assert_agy_published "$DEFAULT_AGY_RELEASE"
claude_compare_snapshot "$CASE/claude-snapshot" 'claude failure'
assert_codex_unchanged
echo '  ok: a failed claude publication names the landed agy half and stops before Codex'

# An undecided publication (status 3, both directories retained, Codex never started)
# needs a fault injected inside the writer during its transaction. The writer is a
# binary now, so that case lives where the transaction does, as a Go test:
# `TestIncompleteRecoveryExitsThreeAndRetainsTheRecord` in
# internal/publication/publish_test.go, and every signal window as its own
# re-executed process in internal/publication/windows_test.go. What the bump does
# with that status is still covered here: the builder maps 3 to "claude publication
# is undecided" and stops before Codex, which `claude-writer-fails-after-agy`
# exercises through the same stop ordering with status 1.

new_case check-refuses-mutated-claude-evidence
printf 'tampered\n' >>"$FIXTURE_ROOT/images/tools/claude/evidence/manifest.json"
ARGS=(--check --repo-root "$FIXTURE_ROOT")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'does not match the pin digest'
assert_log_empty
echo '  ok: --check runs the claude check and refuses tampered evidence'

# --- offline --check ------------------------------------------------------

new_case check-offline
ARGS=(--check --repo-root "$FIXTURE_ROOT")
: >"$CASE/log"
run_agent_versions
[[ $RUN_STATUS -eq 0 ]] || fail "--check must succeed: $RUN_STDERR"
assert_contains "$RUN_OUTPUT" 'agy, claude and Codex scope only'
assert_contains "$RUN_OUTPUT" 'offline committed-input check'
assert_contains "$RUN_OUTPUT" 'not a fresh corroboration'
assert_contains "$RUN_OUTPUT" 'not a signature check'
assert_log_empty
cmp "$FIXTURE_ROOT/images/standard/Dockerfile" "$CASE/original"
echo '  ok: --check is offline, covers all three closures, writes nothing and states its scope'

new_case check-refuses-mutated-agy-evidence
# The agy check must actually run: a mutated evidence byte is its own refusal,
# reported before the codex check ever starts.
printf '{\n' >"$FIXTURE_ROOT/images/tools/agy/evidence/manifest-linux-arm64.json"
ARGS=(--check --repo-root "$FIXTURE_ROOT")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'manifest-linux-arm64.json is '
assert_contains "$RUN_COMBINED" 'the pin says'
assert_not_contains "$RUN_COMBINED" 'signature check'
assert_log_empty

new_case check-refuses-mutated-evidence
printf '{\n' >"$FIXTURE_ROOT/images/tools/codex/evidence/codex-package_SHA256SUMS"
ARGS=(--check --repo-root "$FIXTURE_ROOT")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'does not match the pin digest'
assert_log_empty

new_case check-rejects-cosign
ARGS=(--check --repo-root "$FIXTURE_ROOT" --cosign "$STUB_BIN/cosign")
run_agent_versions
[[ $RUN_STATUS -ne 0 ]] || fail '--check must reject --cosign'
assert_contains "$RUN_COMBINED" 'belongs to --write'
assert_log_empty

new_case write-rejects-missing-cosign
# The reviewed verifier is a write-mode prerequisite: an unusable path is refused
# before any upstream discovery, with no publication.
codex_snapshot "$CASE/snapshot"
ARGS=(--write --repo-root "$FIXTURE_ROOT" --cosign "$CASE/no-such-cosign")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'is not an executable file'
assert_log_empty
codex_compare_snapshot "$CASE/snapshot" 'missing cosign'

new_case write-rejects-relative-cosign
ARGS=(--write --repo-root "$FIXTURE_ROOT" --cosign relative/cosign)
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'must be an absolute path'
assert_log_empty

new_case write-rejects-other-version-before-discovery
# The exact-version check is the writer's own and runs BEFORE any lookup: an
# incompatible verifier must stop the run without resolving a single upstream
# tag. The stub reports v2.2.0 from a sidecar beside the executable.
codex_snapshot "$CASE/snapshot"
mkdir -p "$CASE/other-cosign"
# The stub reports the reviewed version verbatim, so the incompatible verifier is
# that same executable with only the reported version changed.
sed 's/v2\.4\.1/v2.2.0/' "$STUB_BIN/cosign" >"$CASE/other-cosign/cosign"
chmod 0755 "$CASE/other-cosign/cosign"
ARGS=(--write --repo-root "$FIXTURE_ROOT" --cosign "$CASE/other-cosign/cosign")
run_agent_versions
assert_status_fail
assert_contains "$RUN_COMBINED" 'reviewed verifier is v2.4.1'
assert_log_empty
codex_compare_snapshot "$CASE/snapshot" 'incompatible cosign'
echo '  ok: an incompatible verifier is refused before any upstream discovery'

# --- symlinked destinations are refused -----------------------------------

new_case symlink-evidence-dir
codex_snapshot "$CASE/snapshot"
mv "$FIXTURE_ROOT/images/tools/codex/evidence" "$CASE/evidence-moved"
ln -s "$CASE/evidence-moved" "$FIXTURE_ROOT/images/tools/codex/evidence"
run_agent_versions
[[ $RUN_STATUS -eq 1 ]] || fail "a symlinked evidence directory must exit 1, got $RUN_STATUS"
assert_contains "$RUN_COMBINED" 'symlink'
[[ ! -s "$CASE/evidence-moved/release.json.rewritten" ]] || fail 'symlink was written through'
rm -f "$FIXTURE_ROOT/images/tools/codex/evidence"
mv "$CASE/evidence-moved" "$FIXTURE_ROOT/images/tools/codex/evidence"
echo '  ok: a destination reached through a symlink is refused'

# --- every retention call site keeps the bumper's own scratch --------------
#
# The publisher retains its work directory, and names the scratch it was given, on 3
# and after a signal whose rollback restored the sources (128+N). This scratch is what
# it was given for the Codex staging and publication, so the bumper's EXIT trap must
# keep it for exactly those statuses; a decided outcome is the only case where
# deleting it is safe.
#
# `publisher_retained` is consulted at four places — agy, claude, the Codex staging
# step and the Codex publication — and a branch that forgets it deletes a directory
# the publisher has just told a maintainer to recover. One case per site: a compiled
# writer has no seam that can make it exit 3 or 130, so the site under test is a stub
# and the writers before it exit 0, which keeps the run reaching that site.
#
# The scratch is read from the line the bumper prints (both halves of the rule name
# it), never guessed: where `mktemp` puts it depends on the host.
retained_scratch() {
    sed -n 's/.*owner scratch retained at //p' "$CASE/stderr" | tail -1
}

stub_writer() { # $1 = pin-<tool>.sh, $2 = the exit status it reports
    printf '#!/usr/bin/env bash\nexit %s\n' "$2" >"$FIXTURE_ROOT/script/dev/pin-$1.sh"
    chmod 0755 "$FIXTURE_ROOT/script/dev/pin-$1.sh"
}

# The stub for the Codex writer has to answer only the step under test: the bumper
# stages through the same entry point it publishes through.
stub_codex_step() { # $1 = the flag whose step fails, $2 = the status it reports
    cat >"$FIXTURE_ROOT/script/dev/pin-codex.sh" <<SH
#!/usr/bin/env bash
set -u
for argument in "\$@"; do
    if [ "\$argument" = $1 ]; then exit $2; fi
done
exec bash $(printf '%q' "$REPO_ROOT/script/dev/pin-codex.sh") \
    --fixture-upstream $(printf '%q' "$CASE/codex-upstream") "\$@"
SH
    chmod 0755 "$FIXTURE_ROOT/script/dev/pin-codex.sh"
}

new_case signal-status-keeps-scratch
stub_writer agy 130
run_agent_versions
[[ $RUN_STATUS -eq 130 ]] || fail "a signalled writer must keep its status, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "agy publication retains material (130); owner scratch retained at "
retained="$(retained_scratch)"
[[ -n "$retained" ]] || fail 'the bumper named no retained scratch'
[[ -d "$retained" ]] || fail "the bumper deleted the scratch the publisher retained: $retained"
echo '  ok: the agy branch keeps the bumper scratch on 128+N'

new_case retained-agy-status-three
stub_writer agy 3
run_agent_versions
[[ $RUN_STATUS -eq 3 ]] || fail "a status-3 writer must keep its status, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "agy publication retains material (3); owner scratch retained at "
retained="$(retained_scratch)"
[[ -d "$retained" ]] || fail "the agy branch deleted the scratch it named: $retained"
echo '  ok: the agy branch keeps the bumper scratch on 3'

new_case retained-claude-material
stub_writer agy 0
stub_writer claude 3
run_agent_versions
[[ $RUN_STATUS -eq 3 ]] || fail "a status-3 claude writer must keep its status, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "claude publication retains material (3); owner scratch retained at "
retained="$(retained_scratch)"
[[ -d "$retained" ]] || fail "the claude branch deleted the scratch it named: $retained"
echo '  ok: the claude branch keeps the bumper scratch it names'

new_case retained-codex-staging-material
stub_writer agy 0
stub_writer claude 0
stub_codex_step --stage-dir 3
run_agent_versions
[[ $RUN_STATUS -eq 3 ]] || fail "a status-3 codex staging must keep its status, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "codex staging retains material (3); owner scratch retained at "
retained="$(retained_scratch)"
[[ -d "$retained" ]] || fail "the codex staging branch deleted the scratch it named: $retained"
echo '  ok: the codex staging branch keeps the bumper scratch it names'

new_case retained-codex-publication-material
stub_writer agy 0
stub_writer claude 0
stub_codex_step --publish-stage 3
run_agent_versions
[[ $RUN_STATUS -eq 3 ]] || fail "a status-3 codex publication must keep its status, got $RUN_STATUS"
assert_contains "$RUN_STDERR" "recovery material retained; owner scratch retained at "
retained="$(retained_scratch)"
[[ -d "$retained" ]] || fail "the codex publication branch deleted the scratch it named: $retained"
echo '  ok: the codex publication branch keeps the bumper scratch it names'

# The other half of the rule, on a decided failure: status 1 is not retained material,
# so it must not leave the scratch behind either, and the bumper must not claim it does.
# The failure is placed at the publication step — after the bumper has named its scratch
# — because a writer that fails earlier exits before naming one, and a control that
# cannot name the directory it checks is not a control.
new_case failure-status-discards-scratch
stub_codex_step --publish-stage 1
run_agent_versions
[[ $RUN_STATUS -eq 1 ]] || fail "a failed writer must keep its status, got $RUN_STATUS"
assert_not_contains "$RUN_STDERR" 'retains material'
scratch="$(bumper_scratch)"
[[ -n "$scratch" ]] || fail 'a decided failure never named the bumper scratch'
[[ ! -e "$scratch" ]] || fail "a decided failure left the bumper scratch behind: $scratch"
echo '  ok: a decided failure discards the bumper scratch'

echo 'agent-versions black-box tests passed'
