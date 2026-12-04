#!/usr/bin/env bash
# Install the pinned Roc compiler from its GitHub release, verifying the
# per-architecture SHA-256 before anything is extracted. Runs both standalone (as
# root on a Debian/Ubuntu host) and from examples/layers/roc-dev/Dockerfile, which
# declares the pin and the per-architecture digests as build args.
#
# Environment:
#   ROC_VERSION       required; the exact release tag (e.g. 0.1.0)
#   ROC_AMD64_SHA256  required on amd64; sha256 of roc-linux_x86_64-<version>.tar.gz
#   ROC_ARM64_SHA256  required on arm64; sha256 of roc-linux_arm64-<version>.tar.gz
#   ROC_PREFIX        default /opt/roc
#
# The digest is the only thing this build authenticates. The release also carries
# a GitHub release attestation over every asset's SHA-256, but that can only be
# checked online and with a token (`gh release verify-asset`), so the maintainer
# checks it once, when moving the pin (examples/layers/README.md, "Bumping the Roc
# pin"), and the build checks the digest that review recorded.
#
# The result is $ROC_PREFIX/bin/roc plus the release's LICENSE and legal_details
# beside it, root-owned and not writable by the guest, which may run as an
# arbitrary non-root uid (ADR-0001). Roc's package and platform cache is not
# here: it stays in the guest's own writable $HOME/.cache/roc.
#
# This is one of the layer's four shell surfaces where ADR-0017 points at Go;
# examples/layers/README.md, "Why this layer keeps shell where ADR 0017 points at
# Go", records the deviation and the operator sign-off it needs.
set -euo pipefail

# The caller's environment must not decide a refusal. This script also runs
# standalone (see the header), so an exported shell option, a TAR_OPTIONS or GZIP
# entry, or a locale is not assumed clean. Both input checks below compare bytes
# with a filter instead of matching a pattern -- an exported `nocasematch` cannot
# widen `[ ... = ... ]`, and LC_ALL=C fixes which bytes count -- and both tar runs
# below see an emptied environment, so no option can filter a member out of the
# listing while the extraction still sees the archive. The README's bump block
# defends the same two hazards for its own listing ("Bumping the Roc pin").
export LC_ALL=C
# For the `case "$arch"` below: nocasematch would also let another spelling of an
# architecture name through.
shopt -u nocasematch

: "${ROC_VERSION:?ROC_VERSION must be set to the pinned release (e.g. 0.1.0)}"
ROC_PREFIX="${ROC_PREFIX:-/opt/roc}"
# A release tag is three decimal numbers separated by dots. Anything else (latest,
# a nightly name, a path) is refused before it can shape the URL. The filter runs
# as its own command so a failure refuses too, and the comparison is byte for byte
# so no caller option or locale can widen it.
tag_bytes=$(printf '%s' "$ROC_VERSION" | LC_ALL=C tr -cd 0123456789.) || tag_bytes=''
IFS=. read -r tag_major tag_minor tag_patch tag_extra <<<"$ROC_VERSION"
if [ "$tag_bytes" != "$ROC_VERSION" ] || [ -n "$tag_extra" ] ||
    [ -z "$tag_major" ] || [ -z "$tag_minor" ] || [ -z "$tag_patch" ] ||
    [ "$tag_major.$tag_minor.$tag_patch" != "$ROC_VERSION" ]; then
    echo "install-roc: ROC_VERSION is not a release tag: $ROC_VERSION" >&2
    exit 1
fi

# The release names the architectures its own way, and the ELF e_machine value
# (bytes 18-19, little-endian) is what the installed binary must carry.
arch="$(dpkg --print-architecture)"
case "$arch" in
    amd64)
        checksum="${ROC_AMD64_SHA256:?ROC_AMD64_SHA256 must be set on amd64}"
        release_arch=x86_64
        elf_machine=3e00
        ;;
    arm64)
        checksum="${ROC_ARM64_SHA256:?ROC_ARM64_SHA256 must be set on arm64}"
        release_arch=arm64
        elf_machine=b700
        ;;
    *)
        echo "install-roc: unexpected architecture: $arch" >&2
        exit 1
        ;;
esac
# One lowercase SHA-256 and nothing else: the value becomes a checksum record
# below, and any other text could carry a record of its own. Byte for byte, not a
# pattern: an exported `nocasematch` made the old `=~` match an uppercase digest,
# and then curl ran. The filter is its own command so its status is checked:
# inside `[ ... ]` a failure would go unseen.
checksum_bytes=$(printf '%s' "$checksum" | LC_ALL=C tr -cd 0123456789abcdef) ||
    checksum_bytes=''
if [ "${#checksum}" -ne 64 ] || [ "$checksum" != "$checksum_bytes" ]; then
    echo "install-roc: the $arch digest is not one lowercase SHA-256" >&2
    exit 1
fi

top="roc-linux_${release_arch}-${ROC_VERSION}"
asset="${top}.tar.gz"
# mktemp, not a fixed /tmp path: a predictable name in a world-writable
# directory is a pre-planted symlink waiting for curl -o to follow it.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
archive="$work/$asset"

echo "==> install-roc: roc ${ROC_VERSION} into $ROC_PREFIX"
# One variable for the log line and the transfer, so a withdrawn release names
# the exact URL that failed.
url="https://github.com/roc-lang/roc/releases/download/${ROC_VERSION}/${asset}"
echo "==> install-roc: fetch $url"
curl -fSL --retry 3 -o "$archive" "$url"
# --strict: a malformed record fails instead of being skipped with a warning.
printf '%s  %s\n' "$checksum" "$archive" | sha256sum --strict -c -

# The reviewed release shape: one versioned directory holding exactly three
# regular files, read from the archive's own entry types before anything is
# extracted. The digest already fixes the bytes, so this only matters on a bump:
# a release that renames, adds or nests a member, or carries a hard link or
# symlink under a reviewed name, fails here instead of installing something
# nobody reviewed. GNU tar's verbose line is six fields for a directory or a
# regular file; a link adds `link to …` or `-> …`, and a name with a space
# splits, so any other field count is refused as unknown (`?`).
# `env -i … PATH … LC_ALL`: tar and the gzip it runs see no TAR_OPTIONS, GZIP or
# other caller variable that could drop or reshape a member, and the extraction
# below runs under the same emptied environment, so the archive listed here is the
# archive extracted there.
expected="$(printf '%s\n' "d $top/" "- $top/LICENSE" "- $top/legal_details" "- $top/roc" | LC_ALL=C sort)"
entries="$(env -i PATH="$PATH" LC_ALL=C tar --numeric-owner -tvzf "$archive" |
    awk '{ if (NF == 6) print substr($1, 1, 1), $6; else print "?", $0 }' | LC_ALL=C sort)"
if [ "$entries" != "$expected" ]; then
    echo "install-roc: $asset does not hold exactly the regular files roc, LICENSE and legal_details under $top/:" >&2
    printf '%s\n' "$entries" >&2
    exit 1
fi

# Owners are not kept: the archive records uid 1001, which means nothing here.
stage="$work/stage"
mkdir "$stage"
env -i PATH="$PATH" LC_ALL=C tar -C "$stage" --no-same-owner -xzf "$archive"
for member in roc LICENSE legal_details; do
    if [ ! -f "$stage/$top/$member" ] || [ -L "$stage/$top/$member" ]; then
        echo "install-roc: $top/$member is not a regular file" >&2
        exit 1
    fi
done

# An ELF for this machine (magic, 64-bit, little-endian, then e_machine): a
# release whose per-architecture assets were swapped would otherwise install
# cleanly and fail only when the guest runs it.
header="$(od -An -tx1 -N20 "$stage/$top/roc" | tr -d ' \n')"
if [ "${header:0:12}" != 7f454c460201 ] || [ "${header:36:4}" != "$elf_machine" ]; then
    echo "install-roc: $top/roc is not a 64-bit little-endian ELF for $arch (header $header)" >&2
    exit 1
fi

install -d -o root -g root -m 0755 "$ROC_PREFIX" "$ROC_PREFIX/bin"
install -o root -g root -m 0755 "$stage/$top/roc" "$ROC_PREFIX/bin/roc"
install -o root -g root -m 0644 "$stage/$top/LICENSE" "$stage/$top/legal_details" "$ROC_PREFIX/"
echo "==> install-roc: done"
