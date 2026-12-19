#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
[ "$#" -ge 1 ] || { echo 'usage: pnpm-runtime.sh BASE_IMAGE [STANDARD_IMAGE] [--platform linux/ARCH]' >&2; exit 2; }
images=()
platform=()
platform_value=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --platform)
            [ "$#" -ge 2 ] || exit 2
            platform=(--platform "$2")
            platform_value=$2
            shift 2
            ;;
        -*) exit 2 ;;
        *) images+=("$1"); shift ;;
    esac
done
[ "${#images[@]}" -ge 1 ] && [ "${#images[@]}" -le 2 ] || exit 2
container="agent-vm-pnpm-$$-$(date +%s)"
cleanup() { docker rm -f "$container" >/dev/null 2>&1 || true; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
if [ -n "$platform_value" ]; then
    case "$platform_value" in
        linux/amd64) arch=amd64 ;;
        linux/arm64|linux/arm64/v8) arch=arm64 ;;
        *) echo "unsupported --platform: $platform_value" >&2; exit 2 ;;
    esac
else
    arch=$(docker image inspect "${images[0]}" --format '{{.Architecture}}')
    case "$arch" in
        amd64|arm64) ;;
        *) echo "unsupported image architecture: $arch" >&2; exit 2 ;;
    esac
fi
# The image carries no compiler or recipe-contract helper: the harness is a
# linux binary mounted read-only with the checkout, and it carries the audit
# itself. The binary stays inside the mounted checkout so colima-style daemons
# that only share the checkout can see it.
build="$root/target/pnpm-runtime/linux-$arch"
mkdir -p "$build"
(
    cd "$root"
    env -u GOOS -u GOARCH -u GOAMD64 -u GOARM64 -u GOEXPERIMENT -u GOFLAGS -u CGO_ENABLED -u GOWORK \
        GOTOOLCHAIN=auto GOOS=linux GOARCH="$arch" GOAMD64=v1 GOARM64=v8.0 CGO_ENABLED=0 \
        go build -mod=vendor -trimpath -buildvcs=false -o "$build/avm-test" ./cmd/avm-test
)
runner="/source/target/pnpm-runtime/linux-$arch/avm-test"
for image in "${images[@]}"; do
    docker image inspect "$image" >/dev/null
    for pair in 0:0 12345:23456 12345:45678 54321:12345; do
        echo "pnpm runtime: $image uid:gid=$pair HOME=/tmp (network none)"
        docker run --rm --name "$container" "${platform[@]}" --network none --cap-drop ALL --user "$pair" \
            -e HOME=/tmp -v "$root:/source:ro" "$image" \
            "$runner" pnpm-runtime
    done
    echo "pnpm runtime: $image writable HOME overmount"
    docker run --rm --name "$container" "${platform[@]}" --network none --cap-drop ALL \
        --user 12345:23456 --tmpfs /mounted-home:rw,exec,mode=1777 -e HOME=/mounted-home \
        -e PNPM_TEST_OVERMOUNT=1 -v "$root:/source:ro" "$image" \
        "$runner" pnpm-runtime
done
