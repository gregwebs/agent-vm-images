#!/usr/bin/env bash
# Sourced -- never executed -- by script/build/agent-versions.sh and the
# images/tools/*/upgrade-*.sh scripts, which all run `set -euo pipefail`, so
# every upgrade script accepts the same VERSION arguments.

# Reviewed release cooldown, in days. A floating dist-tag (`latest` when the
# caller names none) adopts the newest release the registry published at least
# this long ago, so a maintenance run never pins a same-day release. An explicit
# exact version is a reviewed selection and is not cooled. agy is the one
# exemption: Google's updater manifest names only the current release, so its
# writer cannot authenticate an older selection (ADR 0018).
AGENT_VM_RELEASE_COOLDOWN_DAYS=7

# Print the epoch second N days before now.
cooldown_cutoff_epoch() {
    printf '%s\n' "$(( $(date -u +%s) - AGENT_VM_RELEASE_COOLDOWN_DAYS * 86400 ))"
}

# select_cooldown_version PACKAGE CEILING JSON prints the newest release at or
# below CEILING that the registry published at least
# AGENT_VM_RELEASE_COOLDOWN_DAYS ago. JSON is a registry document carrying
# `versions` in publish order and `time` (the shape `npm view` and `pnpm view`
# both emit). CEILING is included, so a release that is already old enough is
# selected unchanged. A stable ceiling restricts candidates to stable releases;
# a prerelease ceiling (for example dsh's `latest`) keeps its channel.
select_cooldown_version() {
    local package=$1 ceiling=$2 json=$3 cutoff out

    cutoff=$(cooldown_cutoff_epoch)
    if ! out=$(printf '%s' "$json" | jq -r \
        --arg p "$package" --arg c "$ceiling" --argjson cutoff "$cutoff" '
        . as $doc
        | ($doc.versions | if type == "array" then . else [.] end) as $versions
        | ($doc.time // {}) as $when
        | ($versions | index($c)) as $i
        | if $i == null then
              error("\($p): \($c) is not a published version")
          else
              ($c | contains("-") | not) as $stable
              | [ ($versions[:($i + 1)] | reverse)[] as $v
                  | select(if $stable then (($v | contains("-")) | not) else true end)
                  | select(($when[$v] // null) as $t
                      | $t != null
                        and (($t | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) <= $cutoff))
                  | $v ]
              | .[0]
          end
    '); then
        echo "error: cannot select a ${package} release at or below ${ceiling} older than ${AGENT_VM_RELEASE_COOLDOWN_DAYS} days" >&2
        return 1
    fi
    if [ -z "$out" ] || [ "$out" = null ]; then
        echo "error: no ${package} release at or below ${ceiling} is at least ${AGENT_VM_RELEASE_COOLDOWN_DAYS} days old" >&2
        return 1
    fi
    printf '%s\n' "$out"
}

# npm_cooldown_version PACKAGE CEILING prints the newest version at or below
# CEILING that the registry published at least AGENT_VM_RELEASE_COOLDOWN_DAYS
# ago. CEILING is the owning channel's current release; this only supplies the
# publish dates, so a caller can keep GitHub or a native channel as the release
# authority.
npm_cooldown_version() {
    local package=$1 ceiling=$2 json

    if ! json=$(npm view "$package" versions time --json); then
        echo "error: npm could not query ${package} (registry unreachable?)" >&2
        return 1
    fi
    select_cooldown_version "$package" "$ceiling" "$json"
}

# Exit with the standard message when any named tool is absent.
require_tools() {
    local tool
    for tool in "$@"; do
        command -v "$tool" >/dev/null || {
            echo "error: $tool is required" >&2
            exit 1
        }
    done
}

# Print the exact version PACKAGE resolves to at WANTED. WANTED is an exact
# version or a dist-tag (`latest`, `next`, ...); empty means `latest`. One
# `npm view` fetch answers both questions, so a dist-tag and an exact version
# are decided locally from the same response: `dist-tags.<name>` first, else
# WANTED must appear in `versions`. (Asking npm for `PKG@WANTED` instead cannot
# tell an unpublished version from an unreachable registry: both exit 1.)
#
# The dist-tag path is cooled: it returns select_cooldown_version's answer, not
# the tag's current value. An exact version is returned unchanged.
#
# A failed query (offline, DNS, HTTP 5xx, an unknown package) is reported as
# such, never as "not published"; npm's own stderr is left to flow through.
resolve_npm_version() {
    local package="$1" wanted="${2:-}" json kind out

    [ -n "$wanted" ] || wanted=latest

    if ! json=$(npm view "$package" dist-tags versions time --json); then
        echo "error: npm could not query ${package} (registry unreachable?)" >&2
        return 1
    fi
    # npm emits `versions` as a bare string, not a one-element array, when the
    # package has published exactly one version, so normalise before matching.
    kind=$(printf '%s' "$json" | jq -r --arg w "$wanted" '
        (.versions | if type == "array" then . else [.] end) as $versions
        | if .["dist-tags"][$w] != null then "tag"
          elif ($versions | index($w)) != null then "exact"
          else "missing" end
    ')
    case "$kind" in
        tag)
            out=$(printf '%s' "$json" | jq -r --arg w "$wanted" '.["dist-tags"][$w]')
            select_cooldown_version "$package" "$out" "$json"
            ;;
        exact)
            printf '%s\n' "$wanted"
            ;;
        *)
            echo "error: ${package}@${wanted} is not a published version" >&2
            return 1
            ;;
    esac
}
