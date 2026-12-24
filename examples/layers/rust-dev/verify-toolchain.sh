#!/usr/bin/env bash
# Post-install sanity for the rust-dev image. Runs from the Dockerfile as
# `RUN --network=none` with the verifier bundle mounted at /run/rust-verify, and
# standalone from the checkout.
#
# It verifies the *installed* state against the committed pins (exact release and
# host, rustup version, the five host components and the musl target, no extra
# toolchains, minimal profile, auto-install/self-update disabled, the musl
# standard library present, and the paired kache release behind RUSTC_WRAPPER and
# behind the C/C++ shims on PATH) and then invokes real tools. The pin reading and
# the installed-state checks are the layer's own `rust-dev-helper`, so this step
# runs no Python: the same verb was Python's until #187 slice 2, which is why
# example-layers.sh and the pins suite compare both readers on every input. On
# amd64 the Verus check goes beyond `--version`:
# it verifies a trivial contract and requires the `N verified, 0 errors` line, so
# a Verus tree that cannot reach its bundled vstd + z3, or that exits 0 while
# verifying nothing (ADR-0018), fails the build. arm64 keeps the documented no-op:
# upstream publishes no Verus asset there. kache's own probe compiles, stores and
# restores a small Rust library in an isolated cache with no remote, and a
# trivial C file is compiled and run through the shim, so a wrapper, a shim, the
# daemon or the store that is broken fails here instead of in a guest.
#
# Environment:
#   RUST_TOOLCHAIN  required; the exact channel the pins record
#   KACHE_VERSION   required; the exact kache release the pins record
#   KACHE_SHIM_DIR  default /opt/kache/shims
#   KACHE_CONFIG, KACHE_CACHE_DIR  dropped: the verifier proves the installed
#                   binaries against an isolated scratch store, not the image's
#                   policy (which is checked by the Dockerfile separately)
#   VERUS_DIR       default /opt/verus
set -euo pipefail

: "${RUST_TOOLCHAIN:?RUST_TOOLCHAIN must be set to the pinned toolchain}"
: "${KACHE_VERSION:?KACHE_VERSION must be set to the pinned kache release}"
VERUS_DIR=${VERUS_DIR:-/opt/verus}
KACHE_DIR=${KACHE_DIR:-/opt/kache}
KACHE_SHIM_DIR=${KACHE_SHIM_DIR:-/opt/kache/shims}
VERIFY_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# The image's own PATH (see the Dockerfile): the shim farm first, so `cc` and
# friends are kache, then the two toolchain directories.
export PATH=$KACHE_SHIM_DIR:/opt/kache/bin:/opt/cargo/bin:/opt/verus/verus-x86-linux:${PATH}

arch=$(dpkg --print-architecture)
"$VERIFY_DIR/rust-dev-helper" verify-installed "$VERIFY_DIR/rust-toolchain" \
    --arch "$arch" --expect-channel "$RUST_TOOLCHAIN" \
    --rustup-home /opt/rustup --cargo-home /opt/cargo

cargo --version
cargo clippy --version
rustfmt --version

# kache: the wrapper every guest cargo invocation runs through, both binaries of
# the paired release at the pinned version, and a real compile-store-restore
# cycle. The probe is given a scratch HOME because kache logs and caches under it
# even for `--version`, and the image must not carry that state. The image's own
# kache policy is dropped for the duration: this step proves the installed
# binaries work, and it is specified against a kache with no config file, no
# remote and a local store it can throw away. Without this the same script, run
# inside the finished image (and it is, from script/test/rust-example.sh), would
# inherit KACHE_CONFIG and KACHE_CACHE_DIR and silently prove something else.
unset KACHE_CONFIG KACHE_CACHE_DIR
kache_scratch=$(mktemp -d)
[ "${RUSTC_WRAPPER:-}" = "$KACHE_DIR/bin/kache" ] || {
    rm -rf "$kache_scratch"
    echo "verify-toolchain: RUSTC_WRAPPER is '${RUSTC_WRAPPER:-}', not $KACHE_DIR/bin/kache" >&2
    exit 1
}
[ "$(HOME="$kache_scratch" "$KACHE_DIR/bin/kache" --version)" = "kache $KACHE_VERSION" ] || {
    echo "verify-toolchain: kache does not report the pinned release $KACHE_VERSION" >&2
    exit 1
}
[ "$(HOME="$kache_scratch" "$KACHE_DIR/bin/kache-engine" --version)" = "kache $KACHE_VERSION" ] || {
    echo "verify-toolchain: kache-engine does not report the pinned release $KACHE_VERSION" >&2
    exit 1
}
# The C/C++ shims are image state, not a guest setup step (ADR 0015): a farm of
# native symlinks to the pinned binary, first on PATH, with the `.kache-shims`
# marker that makes kache skip the directory when it resolves the real compiler.
# Rust keeps running through RUSTC_WRAPPER alone, so no `cargo` or `rustdoc` link
# belongs here. The compile below then proves the whole chain offline - PATH, the
# shim, the real compiler it finds, and a cache restore - rather than only that
# the links exist.
[ -f "$KACHE_SHIM_DIR/.kache-shims" ] || {
    echo "verify-toolchain: $KACHE_SHIM_DIR carries no .kache-shims marker" >&2
    exit 1
}
for name in cc c++ gcc g++ clang clang++; do
    [ "$(readlink "$KACHE_SHIM_DIR/$name" 2>/dev/null)" = "$KACHE_DIR/bin/kache" ] || {
        echo "verify-toolchain: $KACHE_SHIM_DIR/$name is not a symlink to $KACHE_DIR/bin/kache" >&2
        exit 1
    }
done
for name in cargo rustdoc; do
    [ ! -e "$KACHE_SHIM_DIR/$name" ] || {
        echo "verify-toolchain: $KACHE_SHIM_DIR/$name must not be a shim: Rust runs through RUSTC_WRAPPER" >&2
        exit 1
    }
done
[ "$(command -v cc)" = "$KACHE_SHIM_DIR/cc" ] || {
    echo "verify-toolchain: PATH leads cc to $(command -v cc), not the kache shim" >&2
    exit 1
}
mkdir -p "$kache_scratch/c"
printf 'int main(void) { return 0; }\n' >"$kache_scratch/c/smoke.c"
HOME="$kache_scratch" TMPDIR="$kache_scratch" \
    cc -o "$kache_scratch/c/smoke" "$kache_scratch/c/smoke.c"
HOME="$kache_scratch" "$kache_scratch/c/smoke"
# `doctor` reports findings and still exits 0, so the JSON is what decides: no
# non-optional check may fail, the compile/store/restore probe must pass, and the
# shims the image installs must be reported active (the layer's own
# `rust-dev-helper kache-probe`, built by the helper stage in the Dockerfile).
HOME="$kache_scratch" TMPDIR="$kache_scratch" "$KACHE_DIR/bin/kache" doctor --probe --json \
    >"$kache_scratch/doctor.json"
"$VERIFY_DIR/rust-dev-helper" kache-probe "$kache_scratch/doctor.json"
# Explicitly, not through the EXIT trap: the Verus branch below installs its own.
rm -rf "$kache_scratch"

# Cargo release cooldown: resolve a fresh dependency graph against a local
# registry holding one old and one freshly published version. The project's
# .cargo/config.toml tries to turn the guard off, so the image's environment
# variables must win; dropping either ENV line flips the selected version to
# the younger release. The scratch directory keeps this independent of the
# guest's cache and of the image's kache policy.
cooldown_scratch=$(mktemp -d)
cooldown_project="$cooldown_scratch/project"
cooldown_registry="$cooldown_scratch/registry"
mkdir -p "$cooldown_registry/index/co/ol" "$cooldown_project/src" "$cooldown_project/.cargo" \
    "$cooldown_scratch/build" "$cooldown_scratch/home" "$cooldown_scratch/cargo-home"
printf '[package]\nname = "cooldown-check"\nversion = "0.1.0"\nedition = "2021"\n\n[dependencies]\ncooldown-probe = "1"\n' \
    >"$cooldown_project/Cargo.toml"
printf 'fn main() {}\n' >"$cooldown_project/src/main.rs"
printf '[source.crates-io]\nreplace-with = "local"\n\n[source.local]\nlocal-registry = "%s"\n\n[registry]\nglobal-min-publish-age = "0"\n\n[resolver]\nincompatible-publish-age = "allow"\n' \
    "$cooldown_registry" >"$cooldown_project/.cargo/config.toml"
: >"$cooldown_registry/index/co/ol/cooldown-probe"
for cooldown_version in 1.0.0 1.1.0; do
    cooldown_crate="cooldown-probe-$cooldown_version"
    mkdir -p "$cooldown_scratch/build/$cooldown_crate/src"
    printf '[package]\nname = "cooldown-probe"\nversion = "%s"\nedition = "2021"\n' \
        "$cooldown_version" >"$cooldown_scratch/build/$cooldown_crate/Cargo.toml"
    printf 'pub fn probe() {}\n' >"$cooldown_scratch/build/$cooldown_crate/src/lib.rs"
    tar -C "$cooldown_scratch/build" -czf "$cooldown_registry/$cooldown_crate.crate" "$cooldown_crate"
    cooldown_sha=$(sha256sum "$cooldown_registry/$cooldown_crate.crate")
    cooldown_sha=${cooldown_sha%% *}
    if [ "$cooldown_version" = 1.0.0 ]; then
        cooldown_pubtime=2000-01-01T00:00:00Z
    else
        cooldown_pubtime=2999-01-01T00:00:00Z
    fi
    printf '{"name":"cooldown-probe","vers":"%s","deps":[],"cksum":"%s","features":{},"yanked":false,"links":null,"pubtime":"%s"}\n' \
        "$cooldown_version" "$cooldown_sha" "$cooldown_pubtime" \
        >>"$cooldown_registry/index/co/ol/cooldown-probe"
done
cooldown_lock() {
    local log=$1
    shift
    rm -f "$cooldown_project/Cargo.lock"
    (
        cd "$cooldown_project"
        unset RUSTC_WRAPPER
        env HOME="$cooldown_scratch/home" CARGO_HOME="$cooldown_scratch/cargo-home" \
            TMPDIR="$cooldown_scratch" CARGO_TARGET_DIR="$cooldown_scratch/target" "$@" \
            cargo generate-lockfile --offline
    ) >"$log" 2>&1
}
cooldown_locked_version() {
    awk '/^name = "cooldown-probe"$/{ found=1; next }
         found && /^version = "/{ gsub(/"/, "", $3); print $3; exit }' "$1"
}
cooldown_lock "$cooldown_scratch/inherited.log"
[ "$(cooldown_locked_version "$cooldown_project/Cargo.lock")" = 1.0.0 ] || {
    echo "verify-toolchain: cargo cooldown did not select the old release under the image ENV" >&2
    cat "$cooldown_scratch/inherited.log" >&2
    rm -rf "$cooldown_scratch"
    exit 1
}
cooldown_lock "$cooldown_scratch/opt-out.log" CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE=0
[ "$(cooldown_locked_version "$cooldown_project/Cargo.lock")" = 1.1.0 ] || {
    echo "verify-toolchain: cargo cooldown opt-out did not select the young release" >&2
    cat "$cooldown_scratch/opt-out.log" >&2
    rm -rf "$cooldown_scratch"
    exit 1
}
rm -rf "$cooldown_scratch"

if [ "$arch" = amd64 ]; then
    verus="$VERUS_DIR/verus-x86-linux/verus"
    "$verus" --version
    "$VERUS_DIR/verus-x86-linux/z3" --version

    smoke=$(mktemp -d)
    trap 'rm -rf "$smoke"' EXIT
    cat > "$smoke/smoke.rs" <<'RS'
use vstd::prelude::*;

verus! {
proof fn layer_smoke()
    ensures true,
{
}
}
RS
    smoke_out=$( (cd "$smoke" && "$verus" --crate-type=lib smoke.rs) 2>&1 )
    printf '%s\n' "$smoke_out"
    printf '%s\n' "$smoke_out" |
        grep -Eq 'verification results:: [1-9][0-9]* verified, 0 errors'
fi

echo "== rust-dev layer sanity OK =="
