#!/usr/bin/env bash
# Private graph framing only. Fixtures are never certified standard products.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
layout='' arch='' out=''
while [ "$#" -gt 0 ]; do
    [ "$#" -ge 2 ] || exit 2
    case "$1" in
        --layout) layout=$2 ;;
        --arch) arch=$2 ;;
        --out) out=$2 ;;
        *) echo "usage: $0 --layout DIR --arch ARCH --out NEW_DIR" >&2; exit 2 ;;
    esac
    shift 2
done
[ -n "$layout" ] && [ -n "$out" ] && [ -n "$arch" ] || exit 2
release_bin=$(/bin/bash "$ROOT/script/release/avm-release.sh" --print-binary)
mkdir "$out"
# Caller-provided layouts are read-only here, including their wrapping metadata.
"$release_bin" content inventory --layout "$layout" --arch "$arch" --output "$out/graph.json"
# macOS otherwise synthesizes AppleDouble members forbidden by the OCI contract.
COPYFILE_DISABLE=1 tar -C "$layout" -cf "$out/archive.oci.tar" oci-layout index.json blobs
"$release_bin" content verify-archive --archive "$out/archive.oci.tar" --graph "$out/graph.json"
