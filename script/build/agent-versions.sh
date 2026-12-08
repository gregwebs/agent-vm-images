#!/usr/bin/env bash
# Developer write tool: resolve each single-slot installer block's current
# upstream release, stage the reviewed exact default in its Dockerfile, and — for
# codex, agy and claude — publish the committed payload closure beside it.
#
# Usage: script/build/agent-versions.sh --write [--cosign /abs/cosign] [--repo-root DIR]
#        script/build/agent-versions.sh --check [--repo-root DIR]
#        script/build/agent-versions.sh --help
#
# This is an EXPLICIT developer step, never a build or CI step. Ordinary builds
# consume the committed exact `ARG AGENT_VERSION_*` defaults; nothing resolves
# "latest" at build time. After a run: review `git diff`, run the owning installer
# tests / the Docker audit, edit `script/test/fixtures/installer-egress/selections.tsv`
# for a bumped agy, then commit the reviewed source changes.
#
# It resolves exactly the five sources the single-slot installers install from:
#   - codex:    openai/codex releases/latest tag -> canonical `rust-v<semver>`
#   - opencode: npm `@opencode/cli` latest -> canonical `v2.<semver remainder>`
#   - claude:   downloads.claude.ai native channel `/latest` -> bare `<semver>`
#   - copilot:  npm `@github/copilot` latest -> bare `<semver>`
#   - agy:      Google's per-architecture updater manifest -> bare `<semver>`
# Each resolved version but agy's is then cooled by
# AGENT_VM_RELEASE_COOLDOWN_DAYS (7, in npm-pin.sh): the newest version at or
# below the channel's current release that npm published at least that long ago,
# so a same-day release is not adopted. Codex and claude keep their own release
# channel as the ceiling (the GitHub release and the native channel); npm supplies
# only the publish dates. agy is exempt because its updater manifest names only
# the current release and its writer refuses any other selection (ADR 0018).
# dsh and pi are lock-backed layers with EMPTY version ARGs; their pins (and
# generated LABEL fallbacks) are bumped by images/tools/{dsh,pi}/upgrade-*.sh.
#
# Codex, agy and claude are not just ARG edits: an exact tag (codex), a manifest
# version (agy) or a native channel version (claude) names a release, not bytes, so
# each owning writer resolves both maintained Linux payloads, verifies them (a
# cosign signature and SHA-256 for codex; two agreeing SHA records for agy, which
# publishes no signature; a detached OpenPGP signature over the signed manifest for
# claude) and preflights both payloads, then publishes its pin, its evidence files
# and its ARG as ONE transaction through the shared publication package
# (internal/publication).
#
# The three transactions run agy -> claude -> Codex. agy publishes first because
# its likeliest failure -- the updater manifest moving to a new release between
# resolution and pinning -- then leaves every file untouched. Claude follows,
# before Codex has staged a Dockerfile copy: Codex stages from the Dockerfile
# Claude has already published, and the Codex publication now refuses a staged
# Claude ARG difference outright (Claude has its own owner transaction). `--check`
# validates all three committed closures offline and touches nothing.
#
# GitHub API calls are authenticated with $GH_TOKEN when set; the token never
# appears in diagnostics. Write mode is rejected before any network call under
# GITHUB_ACTIONS, so an accidental workflow reintegration fails instead of
# silently restoring a build-time latest resolution.

set -euo pipefail

script_dir_path="$(dirname "${BASH_SOURCE[0]}")"
# shellcheck source=/dev/null
. "$script_dir_path/npm-pin.sh"

usage() {
    cat <<'EOF'
Usage: script/build/agent-versions.sh --write [--cosign /abs/cosign] [--repo-root DIR]
       script/build/agent-versions.sh --check [--repo-root DIR]
       script/build/agent-versions.sh --help

--write   resolve the current upstream release of each single-slot installer
          block and stage the reviewed exact default in the owning Dockerfile.
          Codex, opencode, claude and copilot adopt the newest release that has
          been published for at least AGENT_VM_RELEASE_COOLDOWN_DAYS (7); agy is
          exempt and follows its updater manifest, which names only the current
          release. For codex this additionally resolves, verifies and preflights both
          maintained Linux payloads and publishes the pin, its evidence and the
          Codex ARG as one transaction; for agy it requires Google's updater
          manifest to name that release and both channels to corroborate the
          bytes, then publishes the pin, its three evidence files and the agy ARG
          as its own transaction; for claude it fetches the signed manifest from
          downloads.claude.ai, verifies it with the committed release key and
          publishes the pin, both evidence files and the Claude ARG as its own
          transaction. The three run agy, then claude, then Codex. Developer write
          tool: no commit, build or push, and it refuses to run under GitHub
          Actions.
--check   validate the committed agy, claude and Codex closures offline (pin
          schema, evidence, both Codex bundles' structure, the Claude signature
          and signer policy, package policy and each single ARG/label). No
          network, no payload archive, no cosign, no writes. It does NOT
          re-verify Codex signatures and does not cover the other tools' ARG
          defaults.

--cosign  the reviewed cosign (v2.4.1) used to verify both legacy .sigstore
          bundles. Required for --write; never downloaded or substituted.
EOF
}

fail() {
    echo "error: $1" >&2
    exit 1
}

repo_root=
write=false
check=false
cosign=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --write)
            write=true
            ;;
        --check)
            check=true
            ;;
        --cosign)
            [ "$#" -ge 2 ] || fail "--cosign requires an absolute path"
            cosign="$2"
            shift
            ;;
        --repo-root)
            [ "$#" -ge 2 ] || fail "--repo-root requires a directory"
            repo_root="$2"
            shift
            ;;
        --help | -h)
            usage
            exit 0
            ;;
        *)
            echo "error: unknown argument: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
    shift
done

if [ "$write" = true ] && [ "$check" = true ]; then
    fail "--write and --check are exclusive"
fi
if [ "$write" != true ] && [ "$check" != true ]; then
    usage >&2
    exit 2
fi
if [ "$check" = true ] && [ -n "$cosign" ]; then
    fail "--cosign belongs to --write; --check is offline"
fi

if [ -z "$repo_root" ]; then
    repo_root="$(cd "$script_dir_path/../.." && pwd)"
fi
[ -d "$repo_root" ] || fail "--repo-root is not a directory: $repo_root"
repo_root="$(cd "$repo_root" && pwd -P)"

codex_writer="$repo_root/script/dev/pin-codex.sh"
[ -f "$codex_writer" ] || fail "missing $codex_writer"
agy_writer="$repo_root/script/dev/pin-agy.sh"
[ -f "$agy_writer" ] || fail "missing $agy_writer"
claude_writer="$repo_root/script/dev/pin-claude.sh"
[ -f "$claude_writer" ] || fail "missing $claude_writer"

if [ "$check" = true ]; then
    echo 'agy, claude and Codex scope only: committed pins, evidence, bundles, the Claude signature and the single ARG/label each.'
    # agy, then claude, then the codex `exec` last: the codex check owns the final
    # status.
    bash "$agy_writer" --check --root "$repo_root" || exit $?
    bash "$claude_writer" --check --root "$repo_root" || exit $?
    exec bash "$codex_writer" --check --root "$repo_root"
fi

if [ "${GITHUB_ACTIONS:-}" = true ]; then
    fail "refusing to run under GitHub Actions: version bumps are an explicit developer step"
fi

# Fail before a lookup so an HTTP-200-but-garbage response reports a per-tool
# message instead of this chokepoint. The reviewed cosign is a write-mode
# prerequisite: nothing here resolves an upstream release until it is present, and
# pin-codex re-checks its exact version before it fetches. Every writer is a
# compiled Go binary now (`avm-pin agy`, `avm-pin claude` and `avm-pin codex`,
# reached through its own `script/dev/pin-*.sh`), so this bumper runs no Python at
# all: the Go toolchain each wrapper compiles with is that wrapper's prerequisite.
# gpg is a claude prerequisite: the pin's signature is verified with it, in a
# private home under /tmp (never TMPDIR: gpg-agent's socket lives there).
require_tools curl jq npm gpg gpgconf
if [ -n "$cosign" ]; then
    case "$cosign" in
        /*) ;;
        *) fail "--cosign must be an absolute path: $cosign" ;;
    esac
    [ -x "$cosign" ] || fail "--cosign is not an executable file: $cosign"
else
    cosign="$(command -v cosign || true)"
    [ -n "$cosign" ] || fail "the reviewed cosign (v2.4.1) is required: install it or pass --cosign /absolute/path"
fi
# The exact-version check is the writer's own, run BEFORE any lookup: an
# incompatible verifier must stop the run without resolving a single upstream
# tag (a lookup that then fails to verify leaves a half-finished bump story).
probe_status=0
bash "$codex_writer" --probe-cosign "$cosign" --root "$repo_root" \
    || probe_status=$?
[ "$probe_status" -eq 0 ] || exit "$probe_status"
cosign_args=("--cosign" "$cosign")

github_latest_tag() {
    local repo=$1 auth=()
    if [ -n "${GH_TOKEN:-}" ]; then
        auth=(-H "Authorization: Bearer ${GH_TOKEN}")
    fi
    # `${auth[@]+...}`: bash 3.2 (macOS) treats an empty array as unset under -u.
    curl -fsSL ${auth[@]+"${auth[@]}"} -H "Accept: application/vnd.github+json" \
        "https://api.github.com/repos/${repo}/releases/latest" | jq -r .tag_name
}

# Canonical semver 2.0.0 grammar (semver.org), as ERE components reused per
# tool below. Each anchor rejects multi-line/whitespace/HTML/interpolation, and
# every character class rejects a shell metacharacter before it can reach a
# Dockerfile ARG.
#   - version core numeric identifier: no leading zero  (0|[1-9][0-9]*)
#   - pre-release identifier: a numeric identifier (no leading zero) OR an
#     alphanumeric identifier (at least one letter or hyphen). A dot-separated
#     list of these, so empty/leading-zero-numeric ids are NOT exact.
#   - build identifier: digits (leading zeros allowed) OR an alphanumeric
#     identifier. A dot-separated list; empty ids are NOT exact.
numeric='(0|[1-9][0-9]*)'
pre_id='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
build_id='[0-9A-Za-z-]+'
semver_core="${numeric}\.${numeric}\.${numeric}"
semver_pre="(-${pre_id}(\.${pre_id})*)?"
semver_build="(\+${build_id}(\.${build_id})*)?"
# claude's owning hook ships no build metadata; opencode/copilot accept the full
# canonical grammar; codex permits only its alpha/beta subset. Each tool regex
# must be NO more permissive than its owning installer, or the bumper would
# commit a value the owning hook rejects (review E1).
claude_re="^${semver_core}${semver_pre}\$"
opencode_re="^${semver_core}${semver_pre}${semver_build}\$"
copilot_re="^${semver_core}${semver_pre}${semver_build}\$"
codex_re="^${semver_core}(-alpha(\.${numeric}){0,2}|-beta(\.${numeric})?)?\$"
# agy's pin and installer accept `X.Y.Z` only, so a
# pre-release or build suffix is refused here rather than committed.
agy_re="^${semver_core}\$"

canonicalize() { # $1 = tool, $2 = raw
    local tool=$1 raw=$2 body
    case "$raw" in
        "" | null)
            fail "${tool} version empty/null"
            ;;
        *[!0-9A-Za-z.+-]*)
            fail "${tool} version has unexpected characters: '${raw}'"
            ;;
    esac
    case "$tool" in
        codex)
            case "$raw" in
                rust-v*) body="${raw#rust-v}" ;;
                v*) body="${raw#v}" ;;
                *) fail "codex tag is not rust-v<semver>: '${raw}'" ;;
            esac
            printf '%s' "$body" | grep -Eq "$codex_re" ||
                fail "codex version is not exact semver: '${raw}'"
            printf 'rust-v%s\n' "$body"
            ;;
        opencode)
            body="$raw"
            printf '%s' "$body" | grep -Eq "$opencode_re" ||
                fail "opencode version is not exact semver: '${raw}'"
            case "$body" in
                2.*) ;;
                *) fail "opencode requires reviewed major 2: '${raw}'" ;;
            esac
            printf 'v%s\n' "$body"
            ;;
        claude)
            printf '%s' "$raw" | grep -Eq "$claude_re" ||
                fail "${tool} version is not exact semver: '${raw}'"
            printf '%s\n' "$raw"
            ;;
        copilot)
            printf '%s' "$raw" | grep -Eq "$copilot_re" ||
                fail "${tool} version is not exact semver: '${raw}'"
            printf '%s\n' "$raw"
            ;;
        agy)
            printf '%s' "$raw" | grep -Eq "$agy_re" ||
                fail "${tool} version is not exact semver: '${raw}'"
            printf '%s\n' "$raw"
            ;;
        *)
            fail "unknown tool: ${tool}"
            ;;
    esac
}

raw_codex="$(github_latest_tag openai/codex)" \
    || fail "codex version lookup failed (openai/codex releases/latest)"
raw_opencode="$(npm view @opencode/cli dist-tags.latest)" \
    || fail "opencode version lookup failed (npm @opencode/cli)"
raw_claude="$(curl -fsSL https://downloads.claude.ai/claude-code-releases/latest)" \
    || fail "claude version lookup failed (downloads.claude.ai/claude-code-releases/latest)"
raw_copilot="$(npm view @github/copilot dist-tags.latest)" \
    || fail "copilot version lookup failed (npm @github/copilot)"
# Google's updater manifest is agy's only release feed: there is no tag this
# repository trusts, and the writer accepts only the release the manifest names.
# The two per-architecture documents are compared here only on the version, which
# is the only field they share; a disagreement means no single release exists.
agy_manifest='https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests'
raw_agy_amd64="$(curl -fsSL "$agy_manifest/linux_amd64.json" | jq -r .version)" \
    || fail "agy version lookup failed ($agy_manifest/linux_amd64.json)"
raw_agy_arm64="$(curl -fsSL "$agy_manifest/linux_arm64.json" | jq -r .version)" \
    || fail "agy version lookup failed ($agy_manifest/linux_arm64.json)"
[ "$raw_agy_amd64" = "$raw_agy_arm64" ] \
    || fail "agy manifests disagree: amd64 names '${raw_agy_amd64}', arm64 names '${raw_agy_arm64}'"

# Resolve EVERY value before touching a file. The first canonicalize turns each
# channel's current release into the tool's grammar; the cooldown step then
# selects the newest version at or below it that npm has published for at least
# AGENT_VM_RELEASE_COOLDOWN_DAYS. A channel value the owning grammar refuses is
# still a hard failure before any registry date query.
codex_ceiling="$(canonicalize codex "$raw_codex")"
opencode_ceiling="$(canonicalize opencode "$raw_opencode")"
claude_ceiling="$(canonicalize claude "$raw_claude")"
copilot_ceiling="$(canonicalize copilot "$raw_copilot")"
agy="$(canonicalize agy "$raw_agy_amd64")"

codex_cooled="$(npm_cooldown_version @openai/codex "${codex_ceiling#rust-v}")" \
    || fail "codex cooldown selection failed"
opencode_cooled="$(npm_cooldown_version @opencode/cli "${opencode_ceiling#v}")" \
    || fail "opencode cooldown selection failed"
claude_cooled="$(npm_cooldown_version @anthropic-ai/claude-code "$claude_ceiling")" \
    || fail "claude cooldown selection failed"
copilot_cooled="$(npm_cooldown_version @github/copilot "$copilot_ceiling")" \
    || fail "copilot cooldown selection failed"

codex="$(canonicalize codex "rust-v${codex_cooled}")"
opencode="$(canonicalize opencode "$opencode_cooled")"
claude="$(canonicalize claude "$claude_cooled")"
copilot="$(canonicalize copilot "$copilot_cooled")"

tool_arg() { # $1 = tool -> ARG name
    case "$1" in
        codex) printf 'AGENT_VERSION_CODEX\n' ;;
        opencode) printf 'AGENT_VERSION_OPENCODE\n' ;;
        copilot) printf 'AGENT_VERSION_COPILOT\n' ;;
    esac
}

file="$repo_root/images/standard/Dockerfile"
[ -f "$file" ] || fail "missing Dockerfile: $file"
work=$(mktemp -d)
# Absolute before anything can be retained: the recovery report is only usable if
# it names a directory that still resolves from wherever the reader is.
work="$(cd "$work" && pwd -P)"
keep_recovery=false
trap 'if [ "$keep_recovery" = false ]; then rm -rf "$work"; fi' EXIT
old_values=()
published_values=()
changed=false
stage_one() { # $1 tool, $2 value, $3 (optional) previous value to report
    local tool=$1 value=$2 previous=${3:-} arg count current
    arg=$(tool_arg "$tool")
    count=$(grep -c "^ARG ${arg}=" "$work/Dockerfile" || true)
    [ "$count" -eq 1 ] || fail "expected exactly one 'ARG ${arg}=' in images/standard/Dockerfile, found ${count}"
    current=$(sed -n "s/^ARG ${arg}=//p" "$work/Dockerfile")
    [ -n "$previous" ] || previous=$current
    old_values+=("$tool ${previous} -> ${value}")
    if [ "$current" != "$value" ]; then
        sed "s|^ARG ${arg}=.*\$|ARG ${arg}=${value}|" "$work/Dockerfile" >"$work/next"
        cp "$work/next" "$work/Dockerfile"
        changed=true
    fi
}

# The committed codex default, before staging rewrites the scratch copy: the
# report must name what the repository actually held.
codex_committed="$(sed -n 's/^ARG AGENT_VERSION_CODEX=//p' "$file")"
agy_committed="$(sed -n 's/^ARG AGENT_VERSION_AGY=//p' "$file")"
claude_committed="$(sed -n 's/^ARG AGENT_VERSION_CLAUDE=//p' "$file")"

# The publisher retains what it printed on 3 (undecided, or an incomplete rollback)
# and after a signal whose rollback restored the sources (128+N). This scratch is what
# it was given for the Codex staging and the Codex publication, so deleting it on those
# statuses would delete the material it just told a maintainer to recover. A decided
# outcome -- 0 published, 1 restored -- is the only case where deleting this is safe.
publisher_retained() { # $1 = the writer's exit status
    local status=$1
    if [ "$status" -eq 3 ]; then
        return 0
    fi
    [ "$status" -gt 128 ]
}

# agy publishes FIRST, in its own transaction: its likeliest failure (the updater
# manifest moving to a new release between the lookup above and this run) then
# leaves every file untouched. It reads the committed Dockerfile itself, so it
# cannot run after Codex has staged a Dockerfile copy: `--publish-stage` masks the
# other single-slot ARGs but not `AGENT_VERSION_AGY`, and would refuse or revert
# the agy default.
agy_status=0
bash "$agy_writer" --version "$agy" --root "$repo_root" || agy_status=$?
if [ "$agy_status" -ne 0 ]; then
    if publisher_retained "$agy_status"; then
        keep_recovery=true
        echo "error: agy publication retains material ($agy_status); owner scratch retained at $work" >&2
    fi
    exit "$agy_status"
fi
# A Codex failure from here on is a PARTIAL bump: agy has already published in its
# own transaction, so a nonzero exit no longer means "nothing was written".
#
# Status 3 is the one Codex outcome that leaves its destinations UNDECIDED (the
# rollback was refused and recovery material was retained), so the clean-failure
# wording would contradict the recovery warning printed immediately above it: the
# operator would be told nothing was published while being told to recover.
report_already_published() { # $1 = the pending tool, $2 = the exit status being returned
    local pending=$1 status=$2 entry summary=""
    [ "${#published_values[@]}" -gt 0 ] || return 0
    for entry in ${published_values[@]+"${published_values[@]}"}; do
        summary="${summary}${summary:+; }${entry}"
    done
    if [ "$status" -eq 3 ]; then
        echo "error: ${summary} was already published (its own transaction); ${pending} is undecided — stop and recover before further edits, builds or commits" >&2
    else
        echo "error: ${summary} was already published (its own transaction); ${pending} was not" >&2
    fi
    for entry in ${published_values[@]+"${published_values[@]}"}; do
        case "$entry" in
            agy\ *)
                echo "Next: set agy ${agy} in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile)." >&2
                ;;
            claude\ *)
                echo "Next: set claude ${claude} in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile)." >&2
                ;;
        esac
    done
}
if [ "$agy_committed" != "$agy" ]; then
    published_values+=("agy ${agy_committed} -> ${agy}")
fi

# Claude publishes SECOND, in its own transaction, and reads the committed
# Dockerfile itself. It must run before Codex stages a Dockerfile copy: the Codex
# publication refuses a staged Claude ARG difference, so it has to stage from a
# Dockerfile Claude has already published.
claude_status=0
bash "$claude_writer" --version "$claude" --root "$repo_root" || claude_status=$?
if [ "$claude_status" -ne 0 ]; then
    if publisher_retained "$claude_status"; then
        keep_recovery=true
        echo "error: claude publication retains material ($claude_status); owner scratch retained at $work" >&2
    fi
    report_already_published claude "$claude_status"
    exit "$claude_status"
fi
if [ "$claude_committed" != "$claude" ]; then
    published_values+=("claude ${claude_committed} -> ${claude}")
fi

# Stage the codex closure: it writes its own complete Dockerfile proposal (the
# six-file set) into the owner's scratch, and the three remaining single-slot ARG
# edits below then apply to that same scratch file. Nothing is published until all
# of them are staged, and the Dockerfile it stages is the one agy and claude have
# already published.
codex_status=0
bash "$codex_writer" --version "$codex" --stage-dir "$work" --root "$repo_root" \
    "${cosign_args[@]}" || codex_status=$?
if [ "$codex_status" -ne 0 ]; then
    if publisher_retained "$codex_status"; then
        keep_recovery=true
        echo "error: codex staging retains material ($codex_status); owner scratch retained at $work" >&2
    fi
    report_already_published codex "$codex_status"
    exit "$codex_status"
fi

stage_one codex "$codex" "$codex_committed"
stage_one opencode "$opencode"
stage_one copilot "$copilot"

# ONE publication for the Dockerfile and the whole codex closure. The shared
# publication package (internal/publication) is the transaction; there is no second
# shell publish and no nested transaction. The owner scratch is named on stderr
# BEFORE the publisher starts: a signal-driven rollback exits from inside the
# transaction (status 128+N, or 3 when the restore was incomplete), so a report
# printed after the call would never be reached.
echo "pin-codex: owner scratch: $work (retained if the publication is undecided)" >&2
publish_status=0
bash "$codex_writer" --publish-stage "$work" --root "$repo_root" \
    || publish_status=$?
if [ "$publish_status" -ne 0 ]; then
    if publisher_retained "$publish_status"; then
        keep_recovery=true
        echo "error: recovery material retained; owner scratch retained at $work" >&2
    fi
    report_already_published codex "$publish_status"
    exit "$publish_status"
fi

echo 'Staged version bumps:'
printf '  %s\n' "${old_values[@]}"
if [ "${#published_values[@]}" -gt 0 ]; then
    echo 'Published closures (each its own transaction, already written to the tree):'
    printf '  %s\n' "${published_values[@]}"
fi
changed_files='images/standard/Dockerfile, images/tools/codex/pin.json and images/tools/codex/evidence/'
if [ "${#published_values[@]}" -gt 0 ]; then
    changed_files="$changed_files, images/tools/agy/"
fi
if [ "$claude_committed" != "$claude" ]; then
    changed_files="$changed_files, images/tools/claude/"
fi
echo "Changed files: ${changed_files}"
if [ "$changed" = false ]; then
    echo 'The codex/opencode/copilot ARG defaults were already current; all three closures were still verified.'
fi
if [ "$agy_committed" != "$agy" ]; then
    echo "Next: set agy ${agy} in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile)."
fi
if [ "$claude_committed" != "$claude" ]; then
    echo "Next: set claude ${claude} in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile)."
fi
echo "Next: review 'git diff', run the installer tests / standard-image audit, then commit."
