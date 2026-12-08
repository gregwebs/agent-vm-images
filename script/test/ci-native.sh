#!/usr/bin/env bash
# Disposable hosted-runner evidence phases, not a user build interface.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"
phase=${1:?phase required}
arch=${2:?native architecture required}
case "$arch:$(uname -m)" in amd64:x86_64 | arm64:aarch64) ;; *) echo 'runner is not requested native architecture' >&2; exit 1 ;; esac
platform="linux/$arch"
BUILDER=$(docker context show)
bash "$ROOT/script/test/require-daemon-builder.sh" || { echo 'daemon-backed builder required' >&2; exit 1; }
mkdir -p target/ci-logs
# Every product build in every phase takes the host-compiled helper as one named
# context (ADR 0017), and each phase is its own process: build it here, once.
helper_context=$(bash "$ROOT/script/build/recipe-contract.sh" --fresh --platform "$platform") ||
    { echo 'cannot compile the recipe-contract helper' >&2; exit 1; }
measure_capacity() {
    local root available
    root=$(docker info --format '{{.DockerRootDir}}')
    available=$(sudo df -Pk "$root" | awk 'NR==2 {print $4}')
    printf 'daemon_root=%s available_KiB=%s\n' "$root" "$available"
    [ "$available" -ge $((25*1024*1024)) ] || { echo 'below 25 GiB full-standard threshold' >&2; return 1; }
}
timed() {
    local label=$1 start status=0
    shift
    start=$SECONDS
    "$@" >"target/ci-logs/$label.log" 2>&1 || status=$?
    cat "target/ci-logs/$label.log"
    printf '%s seconds=%s status=%s\n' "$label" "$((SECONDS-start))" "$status" | tee -a target/ci-logs/durations.txt
    return "$status"
}
# The audit step's host watchdog in build-local.yml is the outer bound, so the
# audit must fail on its own measured wall-clock before it can consume it.
#
# MEASURED: the first green native audit (run 40983540120, commit 02daa91) summed
# every audit leg in target/ci-logs/durations.txt at 1728 s on linux/arm64 and
# 1632 s on linux/amd64: both architectures, both images, the artifact, runtime
# and record legs included (strict egress is a separate job and not in this sum).
# The bound is that maximum plus the 1.44x headroom it always
# carried: 1728 * 1.44 = 2488.3, rounded up to 2489 s, which sits 6900 / 2489 =
# 2.77x under the 6900 s watchdog.
#
# The two numbers that used to be local estimates are now in the same measurement:
# the focused Pi default leg is 63 s (arm64) and 60 s (amd64), the changed
# selection 81 s / 77 s, and the Pi/bridge preparation-policy legs 3 s each, all
# against a real base launcher rather than a diagnostic one.
#
# Never widen it for convenience: an overrun means splitting the consumer legs
# into a second audit step (with its own watchdog inside the same job, because
# images do not survive a job change) and re-checking the 360-minute job total: 20
# prerequisites + 20 capacity + 180 build + 120 audit + 10 upload = 350. No gate
# is ever dropped to fit.
AUDIT_BUDGET_SECONDS=2489
check_audit_budget() {
    local first_line=$1 measured
    measured=$(awk -v first="$first_line" 'NR > first {
        for (field = 1; field <= NF; field++) {
            if ($field ~ /^seconds=/) { sub(/^seconds=/, "", $field); total += $field }
        }
    } END { print total + 0 }' target/ci-logs/durations.txt)
    printf 'audit-budget measured_seconds=%s budget_seconds=%s watchdog_seconds=6900\n' \
        "$measured" "$AUDIT_BUDGET_SECONDS" | tee -a target/ci-logs/durations.txt
    [ "$measured" -le "$AUDIT_BUDGET_SECONDS" ] ||
        { echo "audit wall-clock ${measured}s exceeds its ${AUDIT_BUDGET_SECONDS}s budget" >&2; return 1; }
}
case "$phase" in
    prepare)
        uname -a; df -Pk; docker version; docker buildx version
        docker info; docker system df; docker context show; docker buildx inspect "$BUILDER"
        if ! measure_capacity; then echo 'pre-cleanup capacity is below threshold; reclaiming listed runner SDKs'; fi
        # Explicit runner-owned SDK paths only, never Docker data or toolcache.
        timed runner-sdk-cleanup timeout --kill-after=10s 600 sudo rm -rf \
            /usr/share/dotnet /usr/local/lib/android /opt/ghc /usr/local/share/boost
        measure_capacity
        ;;
    build)
        timed base docker build --builder "$BUILDER" --platform "$platform" -t agent-vm-base:local \
            --build-context "recipe-contract-bin=$helper_context" -f images/Dockerfile images
        measure_capacity
        timed standard docker build --builder "$BUILDER" --platform "$platform" -t agent-vm-standard:local \
            --build-arg BASE_IMAGE=agent-vm-base:local \
            --build-context "recipe-contract-bin=$helper_context" -f images/standard/Dockerfile images
        timed example docker build --builder "$BUILDER" --platform "$platform" -t my-agent-vm:local examples/base-extension
        timed helper-base bash images/build.sh base
        timed helper-standard bash images/build.sh standard
        for image in agent-vm-base:local agent-vm-standard:local my-agent-vm:local; do
            docker image inspect "$image" --format '{{.Id}} {{.Os}}/{{.Architecture}} size={{.Size}} labels={{json .Config.Labels}}'
            [ "$(docker image inspect "$image" --format '{{.Os}}/{{.Architecture}}')" = "$platform" ]
        done
        # Request labels (ADR 0014): each built image carries exactly what its
        # sources and its parent declare, and every value parses. Build phase, not
        # audit: the audit sum has a measured budget and this is three inspections.
        # The base's debian parent carries no request labels, so it has no --inherits.
        docker image inspect agent-vm-base:local >target/ci-logs/base-inspect.json
        docker image inspect agent-vm-standard:local >target/ci-logs/standard-inspect.json
        docker image inspect my-agent-vm:local >target/ci-logs/extension-inspect.json
        timed requests-base python3 script/test/network_requests.py check-image \
            --inspect target/ci-logs/base-inspect.json --dockerfile images/Dockerfile
        timed requests-standard python3 script/test/network_requests.py check-image \
            --inspect target/ci-logs/standard-inspect.json \
            --dockerfile images/standard/Dockerfile \
            --inherits target/ci-logs/base-inspect.json
        timed requests-extension python3 script/test/network_requests.py check-image \
            --inspect target/ci-logs/extension-inspect.json \
            --dockerfile examples/base-extension/Dockerfile \
            --inherits target/ci-logs/base-inspect.json
        ;;
    audit)
        touch target/ci-logs/durations.txt
        audit_durations_start=$(wc -l <target/ci-logs/durations.txt)
        timed node-primitives bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer primitives --platform "$platform"
        timed dsh-default bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer dsh --platform "$platform"
        # The changed leg names the nearest release in the committed selection's own
        # Cordis family. Older releases cannot pass at any comparison mode: their
        # sub-packages declare exact Cordis peers against the reviewed map
        # (4.1.0 / 1.1.0 / 1.1.0 / 1.2.0 for the 0.2.2 line). A changed selection
        # re-resolves without the lock and is compared as a refresh
        # (ADR 0003 § Amended by #134), which is also what keeps this leg from going
        # red on unrelated upstream drift.
        timed dsh-changed bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer dsh --version 0.2.2-rc.4 --platform "$platform"
        timed dsh-policy bash script/test/standard-node-policy.sh agent-vm-base:local --consumer dsh --platform "$platform"
        # Pi and the bridge: the focused consumer legs install both projects cold
        # from the four inputs on the real base launcher, in the production tuple
        # of a disposable container (nothing is published). Measured on a native
        # linux/arm64 daemon: the default selection is 99 s including the archive
        # downloads, the 13 real-layout mutants and the four offline numeric pairs.
        #
        # The changed-selection leg is RED as written: `prepare-project.py`
        # converts a changed Pi by a range resolve instead of importing the
        # selected archive's authenticated shrinkwrap, and the Go candidate
        # comparator then rejects that resolve. It is kept wired so the failure is
        # an audit failure here, with the harness' own evidence, rather than a
        # missing gate; its ~7 s runtime today is a failing fast path, not a cost
        # measure. Nothing on this leg may be relaxed to make it pass.
        timed pi-default bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer pi --platform "$platform"
        timed pi-changed bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer pi --version 0.87.0 --platform "$platform"
        # Pi and the bridge inherit the base manager but own their preparation
        # boundary: an equal request must start zero managers, and every ambient
        # override, project npmrc or registry bypass must be refused before Node.
        # Serial and bounded like every other leg here.
        timed pi-policy bash script/test/standard-node-policy.sh agent-vm-base:local --consumer pi --platform "$platform"
        timed bridge-policy bash script/test/standard-node-policy.sh agent-vm-base:local --consumer bridge --platform "$platform"
        # The Cordis-removal leg: the same committed inputs with the four reviewed
        # overrides removed must be refused (exact peers) or, when the graph is
        # peer-consistent, must reproduce the reviewed map exactly -- at
        # `0.2.1-rc.5` every family is a range, so removing the overrides no longer
        # breaks startup and the leg asserts the map it still does prove. The run
        # then installs the committed inputs and proves readiness. One extra
        # resolution, inside the measured audit budget.
        #
        # That resolution is a derivation, not an acquisition: its lockfile is
        # discarded and its verdict is the map comparison, so it runs with the age
        # window off (#325). With the window on, any upstream publish inside the
        # 777-peer closure turned this leg red for the following 24 hours -- the
        # artifact's cause was a version published 51 seconds after the cutoff --
        # which is a statement about the registry's clock, not about the tree. The
        # window is still enforced wherever a version is acquired: the frozen
        # install this leg goes on to run, `dsh-changed`'s preparation, and the
        # `dsh-policy` matrix below.
        timed dsh-cordis-negative bash script/test/standard-node-consumers.sh agent-vm-base:local \
            --consumer dsh --cordis-negative --platform "$platform"
        # The pinned Node/gh identity in the image itself (#96): versions, the
        # bundled npm/npx, /usr/bin/node and pnpm through it. Seconds, offline.
        timed node-toolchain bash script/test/node-toolchain.sh agent-vm-base:local --platform "$platform"
        timed pnpm-runtime bash script/test/pnpm-runtime.sh agent-vm-base:local agent-vm-standard:local --platform "$platform"
        timed standard-uid-t5 bash script/test/standard-image.sh agent-vm-base:local agent-vm-standard:local --platform "$platform"
        # Artifact mode is the only path that runs the three rendered guest helper
        # sources: the renderer's byte roundtrip proves the guest is sent them, not
        # that they execute, so this leg keeps the rendered probe covered on both
        # native architectures. One more bounded step (~85 s on a native
        # linux/arm64 daemon) inside the same provisional audit sum, so the bound
        # above stands unchanged.
        timed artifact bash script/test/standard-image.sh --artifact agent-vm-standard:local --platform "$platform"
        timed opencode-runtime bash script/test/opencode-runtime.sh agent-vm-base:local agent-vm-standard:local
        timed pi-runtime bash script/test/pi-runtime.sh agent-vm-base:local agent-vm-standard:local
        timed pi-audit-status bash script/test/standard-image.sh --pi-audit-status agent-vm-base:local --platform "$platform"
        timed example-uid docker run --rm --user 12345:23456 --cap-drop ALL --network none -e HOME=/tmp my-agent-vm:local
        printf 'hello from my base extension\nLinux\n12345\n' >target/ci-logs/example-expected
        cmp target/ci-logs/example-expected target/ci-logs/example-uid.log
        prior=$(docker image inspect agent-vm-standard:local --format '{{.Id}}')
        # The stale tag stays inspectable, so record where it came from: this ID is
        # the artifact that existed before the failing build, not its result.
        printf 'stale-tag control: prior agent-vm-standard id %s = prior artifact, not a result of the failing build\n' \
            "$prior" | tee -a target/ci-logs/durations.txt
        if timed bad-version docker build --builder "$BUILDER" --platform "$platform" -t agent-vm-standard:local \
            --build-arg AGENT_VERSION_DSH=latest --build-context "recipe-contract-bin=$helper_context" \
            -f images/standard/Dockerfile images; then
            echo 'invalid exact selection succeeded' >&2; exit 1
        fi
        [ "$(docker image inspect agent-vm-standard:local --format '{{.Id}}')" = "$prior" ]
        # Repository base identity (#95): the base stamps this checkout's manifest,
        # a stale or stamp-less local tag fails both consumers, and the stamp does
        # not depend on untracked context files or on the helper delivery. Native
        # only, because the whole point is the images this host just built.
        timed parent-identity bash script/test/parent-identity.sh agent-vm-base:local --platform "$platform"
        timed final-controls bash script/test/standard-certification.sh
        check_audit_budget "$audit_durations_start"
        ;;
    network-build)
        timed network-base docker build --builder "$BUILDER" --platform "$platform" -t agent-vm-base:local \
            --build-context "recipe-contract-bin=$helper_context" -f images/Dockerfile images
        ;;
    network-audit)
        args=()
        if [ "${NETWORK_OVERRIDES:-false}" = true ]; then args+=(--overrides); fi
        timed strict-egress bash script/test/shipped-installer-network.sh agent-vm-base:local --platform "$platform" ${args[@]+"${args[@]}"}
        ;;
    *) echo "unknown phase $phase" >&2; exit 2 ;;
esac
printf '%s %s PASS\n' "$phase" "$platform" | tee -a target/ci-logs/verdicts.txt
