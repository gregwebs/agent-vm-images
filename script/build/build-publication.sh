#!/usr/bin/env bash
# Sourced -- never executed -- by the build wrappers that publish one executable
# at a shared checkout path (avm-pin, avm-release, example-helper, avm-test).
#
# A wrapper builds into its own stage file and renames the completed file over
# the shared path under a per-output directory lock, the same protocol as
# images/recipe-contract/build.sh. Two builds cannot interleave, and a reader
# resolves either the previous complete binary or the new complete binary:
# `go build -o` must never rewrite a path another process might be reading.
# The lock records the owner pid so a killed publisher can be taken over; an
# empty lock fails closed rather than guessing that it is abandoned.

avm_build_lock_acquire() {
    local lock=$1
    local reap="$lock.reaped.$$"
    local attempt=0 owner current
    while ! mkdir "$lock" 2>/dev/null; do
        attempt=$((attempt + 1))
        if [ "$attempt" -gt 600 ]; then
            echo "cannot publish: another build holds $lock" >&2
            return 1
        fi
        owner=""
        [ ! -f "$lock/pid" ] || owner=$(cat "$lock/pid" 2>/dev/null || :)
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
    if ! printf '%s\n' "$$" >"$lock/pid"; then
        rmdir "$lock"
        return 1
    fi
    AVM_BUILD_LOCK=$lock
}

avm_build_lock_release() {
    if [ -z "${AVM_BUILD_LOCK:-}" ]; then
        return 0
    fi
    local lock=$AVM_BUILD_LOCK
    local retries=0
    # A waiter may hold a reaping claim beside the lock; rmdir cannot remove the
    # lock until that waiter finishes its recheck, so never delete the claim here.
    AVM_BUILD_LOCK=''
    rm -f "$lock/pid"
    until rmdir "$lock" 2>/dev/null; do
        retries=$((retries + 1))
        if [ "$retries" -ge 600 ]; then
            echo "cannot release $lock: a reaping claim remains; inspect it before removing the empty lock" >&2
            return 0
        fi
        sleep 0.1
    done
}

avm_build_cleanup() {
    if [ -n "${AVM_BUILD_STAGE:-}" ]; then
        rm -f "$AVM_BUILD_STAGE"
    fi
    avm_build_lock_release
}
