#!/bin/bash
# Canonical recipe-contract build recipe.
#
# script/build/recipe-contract.sh is its only caller: the helper is compiled with
# the host Go toolchain and reaches an image build as a named build context
# (ADR 0017). The recipe owns the compiler flags so no caller can diverge, and it
# publishes the composed directory the image mounts: the executable and the shell
# wrappers that exec it.
set -euo pipefail

usage() {
    echo 'usage: bash images/recipe-contract/build.sh [--copy-only] ABSOLUTE_COMPOSED_DIRECTORY [ABSOLUTE_COPY_CONTEXT_ROOT]' >&2
    exit 2
}

copy_only=false
if [ "${1:-}" = --copy-only ]; then
    copy_only=true
    shift
fi
[ "$#" -eq 1 ] || [ "$#" -eq 2 ] || usage
# --copy-only exists for a caller that already holds a composed directory (a
# caller-supplied RECIPE_CONTRACT_CONTEXT) and needs a private copy of it: the copy still
# has to happen under the publication lock, or a concurrent build can swap the tree this
# copy is reading.
if [ "$copy_only" = true ] && [ "$#" -ne 2 ]; then usage; fi
output=$1
copy_root=${2:-}
case "$output" in
    /*) ;;
    *) usage ;;
esac
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
main=./images/recipe-contract/cmd/recipe-contract
case "$root" in
    "$output" | "$output"/*) echo "composed directory must not contain the repository: $output" >&2; exit 2 ;;
esac
if [ -n "$copy_root" ]; then
    case "$copy_root" in
        /*) ;;
        *) echo "copy destination must be absolute: $copy_root" >&2; exit 2 ;;
    esac
    case "$root" in
        "$copy_root" | "$copy_root"/*) echo "copy destination must not contain the repository: $copy_root" >&2; exit 2 ;;
    esac
    # A flag that names a directory is not a grant to write there: the destination must be
    # one this invocation creates, so --copy-to can never rewrite, or delete, anything the
    # caller already had. mkdir is the ownership proof, which is why nothing here removes
    # the destination first.
    case "$copy_root" in
        "$output" | "$output"/*) echo "copy destination must not be inside the composed directory: $copy_root" >&2; exit 2 ;;
    esac
    case "$output" in
        "$copy_root" | "$copy_root"/*) echo "copy destination must not contain the composed directory: $copy_root" >&2; exit 2 ;;
    esac
    if [ -e "$copy_root" ]; then
        echo "refusing to copy into $copy_root: it already exists (this invocation creates its own destination)" >&2
        exit 2
    fi
fi

# The publish step replaces only a directory this recipe wrote, so the marker is
# the ownership proof: deleting or renaming over anything else would destroy a
# caller's tree (`build.sh "$HOME"` is one typo away).
marker=.recipe-contract-composed

# The composed directory is mounted read-only into audit containers and read by
# numeric users, so publication cannot inherit a private umask.
umask 022
stage=''
[ "$copy_only" = true ] || stage="$output.stage.$$"
trap 'if [ -n "$stage" ]; then rm -rf "$stage"; fi' EXIT
if [ "$copy_only" = true ]; then
    # A caller that hands this recipe a composed directory gets only a copy of the tree this
    # recipe wrote: the marker is the same ownership proof the publish step uses.
    if [ ! -d "$output" ] || [ ! -f "$output/$marker" ]; then
        echo "refusing to copy $output: it has no $marker, so this recipe did not write it" >&2
        exit 2
    fi
else
    mkdir -p "$(dirname "$output")"
    # A previous stage from a killed run must not contribute stale files.
    rm -rf "$stage"
    mkdir -m 0755 "$stage"

    # -mod=vendor makes a missing vendor tree a build failure instead of a proxy
    # download: a build never fetches modules (ADR 0001 § Amended by #75). -trimpath
    # and -buildvcs=false keep the checkout's location and history out of the binary.
    (cd "$root" && GOWORK=off GOFLAGS='' CGO_ENABLED=0 \
        go build -mod=vendor -trimpath -buildvcs=false -o "$stage/recipe-contract" "$main")

    chmod 0755 "$stage/recipe-contract"
    # The mount carries a closed set: the executable and the wrappers that exec it
    # inside the container. Copying a list rather than the directory is what keeps a
    # source, a testdata file or a stray untracked file out of the mount, and -p keeps
    # the reviewed wrapper modes (0644 run-report.sh, 0755 the other three).
    for wrapper in download.sh run-install.sh run-pnpm.sh run-report.sh; do
        cp -p "$root/images/recipe-contract/$wrapper" "$stage/$wrapper"
    done
    printf 'recipe-contract composed directory\n' >"$stage/$marker"
    # Record what the binary is so a caller-supplied context cannot be reused for a
    # different target: the adapters compare this before honouring
    # RECIPE_CONTRACT_CONTEXT. Both real callers pass GOOS/GOARCH explicitly; a direct
    # invocation records `unknown-unknown`, which refuses every later reuse rather
    # than claiming a target the recipe was never told.
    printf '%s-%s\n' "${GOOS:-unknown}" "${GOARCH:-unknown}" >"$stage/.recipe-contract-platform"
fi

# Publication is serialized. Two builds of one output (a suite run beside an
# `images/build.sh` run, say) must not interleave the two renames, so
# one cannot move the directory out from under the other. Each rename is atomic,
# but the swap is still two of them: a reader that resolves the path in that
# microsecond window sees it absent. The window is exclusive to publishers and an
# already-open reader keeps the old inode, which is why the previous tree is only
# removed after the new one is in place. The owner pid lets a killed publisher be
# taken over. A lock without a pid, or a killed reaper's claim, requires manual
# inspection after the bounded wait; age alone cannot prove it is abandoned.
lock="$output.publish-lock"
reap="$output.reaped.$$"
attempt=0
while ! mkdir "$lock" 2>/dev/null; do
    attempt=$((attempt + 1))
    if [ "$attempt" -gt 600 ]; then
        echo "cannot publish $output: another build holds $lock" >&2
        exit 1
    fi
    owner=""
    [ ! -f "$lock/pid" ] || owner=$(cat "$lock/pid" 2>/dev/null || :)
    # Only one waiter may reap a dead owner. Re-read under the claim: the
    # original observation might describe a lock already replaced by a waiter.
    # Empty locks fail closed (the owner may not have written its pid yet).
    if [ -n "$owner" ] && ! kill -0 "$owner" 2>/dev/null && mkdir "$lock/reaping" 2>/dev/null; then
        current=$(cat "$lock/pid" 2>/dev/null || :)
        if [ "$current" = "$owner" ] && ! kill -0 "$current" 2>/dev/null; then
            mv "$lock" "$reap"
            rm -rf "$reap"
            continue
        fi
        rmdir "$lock/reaping"
    fi
    sleep 0.1
done
printf '%s\n' "$$" >"$lock/pid"
# Do not unlink a waiter's reaping claim during cleanup. rmdir cannot remove
# the lock until that waiter has finished checking the owner, so a claim always
# protects the same directory generation through its recheck and rename.
cleanup() {
    rm -rf "$stage"
    rm -f "$lock/pid"
    local retries=0
    until rmdir "$lock" 2>/dev/null; do
        retries=$((retries + 1))
        if [ "$retries" -ge 600 ]; then
            echo "cannot release $lock: a reaping claim remains; inspect it before removing the empty lock" >&2
            return
        fi
        sleep 0.1
    done
}
trap cleanup EXIT

# Publish by rename: a reader either sees the previous complete directory or this
# one, never a half-built tree, and a failed build leaves the previous result in
# place instead of a stale "successful" binary that no one rebuilt. The previous
# tree is unlinked only here, after the swap, so nothing is deleted while it is
# still the path a reader would resolve.
if [ "$copy_only" = false ] && [ -e "$output" ]; then
    if [ ! -d "$output" ] || [ ! -f "$output/$marker" ]; then
        echo "refusing to replace $output: it has no $marker, so this recipe did not write it" >&2
        exit 2
    fi
    previous="$output.previous.$$"
    mv "$output" "$previous"
    mv "$stage" "$output"
    rm -rf "$previous"
elif [ "$copy_only" = false ]; then
    mv "$stage" "$output"
fi

# A caller that keeps running the helper cannot use a path another publisher swaps: the two
# renames above leave a window in which $output is absent, which is why this recipe
# serializes publication at all. The copy is taken here, with the lock still held and
# $output in place, and it is what a suite runs instead -- so a concurrent build can never
# pull the binary out from under a reader. The copy root is a context root like the one
# holding $output: it carries `out/`.
if [ -n "$copy_root" ]; then
    # mkdir, not mkdir -p: the destination must be one this invocation creates. A copy that
    # fails part-way removes what it created, so a refused or failed run leaves nothing.
    mkdir "$copy_root"
    if ! mkdir "$copy_root/out" || ! cp -R "$output"/. "$copy_root/out"/; then
        rm -rf "$copy_root"
        exit 1
    fi
fi
