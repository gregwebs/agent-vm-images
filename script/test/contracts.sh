#!/usr/bin/env bash
# Image-only fast gates. Explicit list prevents accidentally running installers.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"
guard_only=false
case "${1:-}" in
    '') [ "$#" -eq 0 ] || exit 2 ;;
    --guard-only) [ "$#" -eq 1 ] || exit 2; guard_only=true ;;
    *) echo "usage: $0 [--guard-only]" >&2; exit 2 ;;
esac
missing=false
for tool in bash git gpg jq node npm python3 timeout shellcheck actionlint cargo; do
    if ! command -v "$tool" >/dev/null; then echo "missing prerequisite: $tool" >&2; missing=true; fi
done
[ "$missing" = false ] || exit 1
# A tool that cannot report a version still gets the "required, got ..." message.
version=$(actionlint -version | head -n 1) || version=unknown
[ "$version" = v1.7.7 ] || { echo "actionlint v1.7.7 required, got ${version:-nothing}" >&2; exit 1; }
version=$(shellcheck --version | sed -n 's/^version: //p') || version=unknown
[ "$version" = 0.11.0 ] || { echo "shellcheck 0.11.0 required, got ${version:-nothing} (script/dev/install-shellcheck.sh)" >&2; exit 1; }
timeout --version | grep -q 'GNU coreutils' || { echo 'GNU timeout required (macOS: coreutils gnubin on PATH)' >&2; exit 1; }
# Go owns the recipe-contract build helper. GOTOOLCHAIN=auto lets go.mod select the
# patch release; a stale local linter must fail rather than silently accept.
command -v go >/dev/null || { echo 'missing prerequisite: go (install Go; go.mod selects the toolchain via GOTOOLCHAIN=auto)' >&2; exit 1; }
# The module owns the linter pin, so this gate and the review notes cannot drift
# from one another; installing the same version is CONTRIBUTING's job.
lint_want=$(<"$ROOT/golangci-lint.version")
lint_version=$(golangci-lint --version 2>/dev/null | sed -n 's/.*has version \([^ ]*\) .*/\1/p') || lint_version=unknown
[ "${lint_version:-}" = "$lint_want" ] || {
    echo "golangci-lint $lint_want required, got ${lint_version:-nothing} (bash script/dev/install-golangci-lint.sh)" >&2
    exit 1
}
contract_module="$ROOT"
# The formatter must come from the toolchain the module selects, not from PATH:
# an older gofmt there would silently reformat to a different style. Every step is
# status-checked separately so a missing or failing formatter cannot pass on empty
# output.
if selected_goroot=$(cd "$contract_module" && GOTOOLCHAIN=auto go env GOROOT); then :; else
    status=$?; echo 'cannot select Go formatter toolchain' >&2; exit "$status"
fi
formatter="$selected_goroot/bin/gofmt"
[ -x "$formatter" ] || { echo "missing formatter: $formatter" >&2; exit 1; }
# Upstream vendor bytes are never reformatted: the vendor tree is a verbatim
# module copy whose only authenticator is the drift gate, so a formatter rewrite
# would look like a local (reviewed) change. The file list is passed explicitly
# because `-l .` walks vendor/.
# The module is the repository root, which also holds ignored scratch (target/)
# and the self-contained example modules, so the package set is named explicitly
# instead of `./...`. go list resolves it, which keeps new directories included
# as long as they belong to one of these roots.
# The pin suites are black-box: they build fixture closures, drive the shipped
# entry points as child processes and need gpg. They are named here so the
# formatter, the vet pass and the linter see them, but they are NOT part of the
# fast `go test` aggregate below -- they run once, in the slow section, as the one
# place their cases are listed. A single root keeps them out of that aggregate by
# construction rather than by an exclusion list that can rot.
go_packages=(./internal/... ./images/... ./cmd/...)
harness_packages=(./script/test/pinsuite/...)
# An example layer's own helper is a module of its own (ADR 0017), so the root
# module's package patterns cannot cross into it: each is formatted, vetted, linted,
# tested and vendor-checked as the separate module it is. The Dockerfile stage
# compiles each with `-mod=vendor` under `--network=none`, so its gates run the same
# way instead of reaching a proxy. Both modules are listed here by name; a helper
# module nobody lists would be built by an image and checked by nothing.
helper_modules=(
    "$contract_module/examples/layers/rust-dev/helper"
    "$contract_module/examples/layers/go-dev/helper"
)
if package_dirs=$(cd "$contract_module" && GOTOOLCHAIN=auto go list -f '{{.Dir}}' "${go_packages[@]}" "${harness_packages[@]}"); then :; else
    status=$?; echo 'cannot list the module packages' >&2; exit "$status"
fi
helper_dirs=''
for helper_module in "${helper_modules[@]}"; do
    if listed=$(cd "$helper_module" && GOTOOLCHAIN=auto GOFLAGS=-mod=vendor go list -f '{{.Dir}}' ./...); then :; else
        status=$?; echo "cannot list the example helper module packages: $helper_module" >&2; exit "$status"
    fi
    helper_dirs="$helper_dirs
$listed"
done
package_dirs="$package_dirs
$helper_dirs"
format_files=()
while IFS= read -r format_dir; do
    [ -n "$format_dir" ] || continue
    while IFS= read -r -d '' format_file; do format_files+=("$format_file"); done \
        < <(find "$format_dir" -maxdepth 1 -name '*.go' -print0)
done <<<"$package_dirs"
[ "${#format_files[@]}" -gt 0 ] || { echo 'cannot list Go files to format' >&2; exit 1; }
if format_output=$(cd "$contract_module" && "$formatter" -l ${format_files+"${format_files[@]}"}); then :; else
    status=$?; echo "formatter failed: $formatter (status $status)" >&2; exit "$status"
fi
[ -z "$format_output" ] || { printf '%s\n' "$format_output" >&2; exit 1; }
(cd "$contract_module" && GOTOOLCHAIN=auto go test ./internal/buildcheck)
# Two gates that must run on every PR, including the guard-only mode that skips
# the suites below. Both are Go tests with no child process and no network:
#
#  * the helper module's import boundary (invariant 32) replaces the Python audit
#    hook the Rust suites installed until #245 -- `os/exec` and `net/http` may
#    appear only in the files one committed list names;
#  * the vendored-copy drift gate: after slice 4a of #187 the root module vendors
#    the example layer's helper module, so an edit to the layer that is not
#    re-vendored changes the image while `avm-pin` keeps building the old copy.
#    It derives the imported closure offline (GOPROXY=off, vendor-only) and
#    compares the files byte for byte.
# The helper's filter is repeated in the default mode's `go test ./...`, which is
# deliberate: the boundary is cheap and it is the one gate a guard-only run must
# not lose. It is one register in one file (#188 G2: rust-dev's helper test owns the
# table) and it classifies both layers' helper modules and the root `avm-pin`
# closure, so a go-dev source file that gains `os/exec` is refused here too.
# `-count=1` is not cosmetic: the test scans *other* modules' sources, and Go's test
# cache would otherwise answer from a cached pass while those bytes changed. A
# cached result here is not a source scan (#251 review).
(cd "${helper_modules[0]}" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go test -count=1 \
    -run 'TestImportsAreReviewed|TestImportBoundaryControls' .)
(cd "$contract_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go test ./internal/vendordrift)
# Vendor mode: dependencies are committed, so the gates never reach a module
# proxy. A missing vendor tree fails here instead of downloading.
#
# `go build` sits beside every `go vet` because vet type-checks a package *with*
# its _test.go files in the package, so a non-test file calling a test-only
# helper resolves there and only `go build`, which omits those files, reports it
# (#341: dshverify's fixture.go called caseWord from suite_test.go, and every
# vet and test gate was green over the broken tree).
(cd "$contract_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go vet "${go_packages[@]}" "${harness_packages[@]}")
(cd "$contract_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go build "${go_packages[@]}" "${harness_packages[@]}")
(cd "$contract_module" && golangci-lint run "${go_packages[@]}" "${harness_packages[@]}")
for helper_module in "${helper_modules[@]}"; do
    (cd "$helper_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go vet ./...)
    (cd "$helper_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go build ./...)
    (cd "$helper_module" && golangci-lint run ./...)
done
# The composed helper is shared by every suite below and by the Rust graph guard,
# so it is built once here: after the lint gates, because the formatter suite
# replaces `go` and must stop at vet.
contract_context=$(bash "$ROOT/script/build/recipe-contract.sh" --native) ||
    { echo 'cannot build the native recipe-contract helper' >&2; exit 1; }
export RECIPE_CONTRACT_CONTEXT="$contract_context"
# The committed repository base identity is derived from tracked bytes, so a
# stale manifest or extension default is a source defect every mode can see
# without Docker. It runs after the helper export so a formatter failure above
# still stops the gate first.
bash script/build/base-inputs.sh --check
# The images run #!/bin/sh under dash; macOS sh is bash 3.2 and parses bashisms.
if command -v dash >/dev/null; then posix_sh='dash'
elif [ "${GITHUB_ACTIONS:-}" = true ]; then echo 'dash required on CI for #!/bin/sh syntax checks' >&2; exit 1
else posix_sh='sh'; echo 'note: dash not on PATH; #!/bin/sh syntax checked with sh -n' >&2
fi
if [ "$guard_only" = false ]; then
    (cd "$contract_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go test "${go_packages[@]}")
    # The example helper's own tests, in its own module. The two that matter here
    # are the fixture-seam absence test (it builds the shipped and the
    # `example_fixture` binary and holds the shipped one to carrying no seam) and
    # the kache-probe cases.
    for helper_module in "${helper_modules[@]}"; do
        (cd "$helper_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go test ./...)
    done
    # Regeneration-plus-diff is the vendor drift gate: `go mod vendor` does not
    # authenticate edits to the committed tree and `go mod verify` never reads it.
    # It downloads through GOPROXY/GOSUMDB, so it is default-mode only.
    bash script/test/recipe-contract-vendor.sh
    bash script/test/example-helper-vendor.sh examples/layers/rust-dev/helper
    bash script/test/example-helper-vendor.sh examples/layers/go-dev/helper
    python3 script/test/recipe-contract-oracle.py
    node script/test/recipe-contract-oracle.mjs
    python3 script/test/recipe-contract-adapters.py
    # Pinned third-party release artifacts (#96): the offline case table for the
    # installer and the fault-injection table for the maintenance writer, named
    # here because this file is the list of what runs.
    bash script/test/artifact-pins.sh
    # The pin writers' own harnesses, in Go and in one place: the artifact
    # maintenance table (#96, #179), the agy owner writer's (#131, #182), the
    # Codex payload closure's (#97, #203), the Claude closure's (#98, #202), the
    # dsh installed-payload gate (#213 slice 5, #265), the dsh preparation and
    # owning-install suite (#213 slice 6, #266), the dsh upgrade workflow
    # (#213 slice 7, #267) and the pnpm bootstrap suite (#211) drive the shipped
    # entry points end to end and hold the
    # fixture builders their shell suites call. They run
    # concurrently: each suite compiles into its own path, and the wrappers'
    # shared output is installed by rename, so a reader never sees a
    # half-written binary. `-v` is required, not cosmetic: each suite prints its
    # own case count and floor, and a passing run is exactly when that count has
    # to be readable, so the package summariser may not swallow it. This line stays
    # unfiltered: a suite's floor is a whole-suite property, and `-run` there fails
    # unless the suite's own acknowledgement variable says this run is not a gate
    # (AGENT_VM_DSH_VERIFY_ALLOW_PARTIAL_RUN, AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN,
    # AGENT_VM_DSHUPGRADE_ALLOW_PARTIAL_RUN).
    #
    # -timeout 30m: the dsh upgrade suite is serial (it must be: its signal rows are
    # timing-sensitive) and measures 252 s for one rotation and 509 s for -count=2 on
    # a developer machine, against go test's default 10 m per package binary. Three
    # times one rotation and just under four times two rotations is the margin this
    # needs on a loaded CI runner; the job's own ceiling is #276's, not this line's.
    (cd "$contract_module" && GOFLAGS=-mod=vendor GOTOOLCHAIN=auto go test -v -timeout 30m "${harness_packages[@]}")
    # The bumper's own table: it drives all three writers in one run and is the
    # end-to-end caller of the fixture builder the pin suites share
    # (`script/dev/avm-test.sh`; the Claude and Codex hook suites and the
    # vendored-installer suite below call it too), so leaving it ungated leaves
    # that seam unexercised in CI.
    bash script/test/agent-versions.sh
    # The committed Codex payload closure (#97) is the Go table above: the offline
    # pin/evidence/archive/preflight cases and the owner writer's staging rules.
    # The hook and the real patched installer are below; the real pin, real cosign
    # and the two native architecture rows are the evidence phase's work, never
    # this aggregate.
    # The committed agy pin (#131) is hash-only: the owner writer's two-channel
    # corroboration, latest-only refusal and five-file transaction are the Go
    # table above; the hook/verifier pair that gates the layer is below. Both are
    # hermetic; the real pin and the finished image are the evidence phase's work.
    # The committed Claude payload closure (#98) is the Go table above: the offline
    # pin/evidence/signature/layout/preflight cases and the owner writer's staging
    # rules. The hook/vendor pair and the real-transport redirect policy are in
    # their own suites below; the real pin and the finished image are the evidence
    # phase's work.
    # The restricted-egress gate's stream assertions and its addon policy are the
    # parts a native run cannot check cheaply: the allow-list log shape, the `-`
    # placeholder row, and whether a learned redirect target keeps the HTTPS/port/
    # credential rules. Both replay the production functions/config offline.
    bash script/test/shipped-installer-network.sh --self-test
    python3 script/test/installer-egress-addon.py
    # The Rust example's pinned toolchain closure (#102): the interface table over
    # the shipped reader and the maintenance writer's staging/publication faults.
    # Both are hermetic and drive built Go programs; the real updater and the
    # native installer are never run here. Since #245 each is a frozen table of
    # claims about one implementation -- see each suite's header for what that
    # costs -- and the pins suite refuses a reference to a deleted reader. Each one
    # still scans its fixtures for the names of the machinery that ran the deleted
    # programs (`guards.install`, the OS re-exec and its program list).
    python3 script/test/rust-toolchain-pins.py
    python3 script/test/rust-toolchain-maintenance.py
    # The Go example's gopls closure (#103): the real-go pin/install table and the
    # maintenance writer's faults. Native Go runs only inside the OS sandbox, and
    # --go-root is the already selected go1.27.3 root, so nothing downloads a
    # compiler; both suites refuse any other toolchain.
    python3 script/test/gopls-closure-pins.py --go-root "$selected_goroot"
    python3 script/test/gopls-closure-maintenance.py --go-root "$selected_goroot"
    # The gopls closure reader (#249, one-sided since #254): the layer's own `check`
    # over the committed bytes and a mutant corpus, in 13 families with their own floors,
    # plus the deletion guard that holds no copy of the deleted implementations returns.
    # It builds the host helper with the same flags the layer's stage uses, so it needs no
    # daemon.
    python3 script/test/gopls-closure-parity.py
    # The gopls *staging* writer (#252, one-sided since #254): `avm-pin gopls stage` over
    # the synthetic fixture closure, held to the values frozen while the comparison was
    # still live (status, refusal line, every written file's digest and mode, the module
    # objects asked for). The real-release leg of the same suite needs the reviewed proxy,
    # so it is `--same-release` and never part of this gate.
    python3 script/test/gopls-stage-parity.py --go-root "$selected_goroot"
    # The gopls *writer* (#253 step 7, one-sided since #254): every row of the plan's table
    # runs `avm-pin gopls-upgrade` through its launcher over a scratch checkout and holds it
    # to the values frozen while the comparison was still live -- status, classified stream,
    # every changed path with its mode and digest, the declared TMPDIR entries and R01's
    # module objects. The shell writer it was compared against is deleted. `-u`: the suite
    # prints `row N/M` before each row, so a stall names its row instead of hanging
    # silently, and the row census and the floors are printed on every run.
    python3 -u script/test/gopls-writer-parity.py --go-root "$selected_goroot"
    for suite in agent-versions apt-sources agy-installer claude-installer codex-installer copilot-installer copilot-verify \
        opencode-installer opencode-pnpm-prepare-lock opencode-pnpm-install opencode-pnpm-upgrade \
        opencode-plugins-verify run-pnpm pi-install pi-bridge-install \
        pi-prepare-lock pi-verify pi-wrapper shipped-installer-contracts tool-access \
        vendored-installers upgrade-scripts \
        install-build-ca install-shellcheck install-zellij host-watchdog transactional-publish \
        standard-certification build-entrypoint contracts-formatter release-content release-operations release-http \
        ci-boot-bind ci-boot-runtime ci-boot-evidence ci-boot-prepare; do
        echo "=== $suite ==="
        bash "script/test/$suite.sh"
    done
    # The ci-boot-bind self-check is only worth its runtime while it still fails, and it is the
    # guard for the maintenance pins, not something these suites exercise (#92).
    python3 script/test/ci-boot-bind-mutants.py
    node script/test/pnpm-lock-inputs.mjs
    # issue #52 Phase 0 selected-shrinkwrap vectors: replay the authenticated
    # 0.87.0 identity/occurrence/SRI/edge/optional/peer comparison and its five
    # offline mutants. Data-only; no manager, network or committed 0.87 lock.
    python3 script/test/pi-shrinkwrap-vectors.py
    # issue #52 C3 additive defences: the converter's synthesis/delta vectors over
    # the Phase 0 evidence, and the installed-byte checker's real-layout mutant
    # table. Both are hermetic; the checker consumes a fixture graph through the
    # contract CLI seam and never a package manager.
    node script/test/pi-shrinkwrap.mjs
    node script/test/pi-installed-bytes.mjs
    # The focused harness's loader model: a nested `node_modules` inside the bridge is
    # what the bridge's own import reaches first, so the report has to resolve from
    # the requiring directory instead of naming the expected path. Synthetic trees
    # only; the container leg compares the answer with the reviewed one.
    python3 script/test/fixtures/standard-node-pi.py resolution-self-test
    # The production root-command proof, against the same real isolated layout: the
    # installer and the verifier both run this checker before executing installed Pi
    # code, so its refusals are what makes that ordering worth anything.
    node script/test/pi-runtime-check.mjs
    # Focused consumer drivers, including the Pi/bridge one
    # (`standard-node-pi.py`): the argument grammar, the independent shrinkwrap
    # comparator against the committed authenticated 0.87.0 vectors, and the
    # MANDATORY five-case fake-Docker subset -- the whole ordered leg, a fake 6/6
    # byte success, a missing evidence fixture, an unreviewed edge in the
    # authenticated shrinkwrap and the two-record split. Those five run here on
    # every invocation. The other seventeen plumbing cases are gated behind
    # AGENT_VM_PI_PLUMBING_SELF_TEST=1 (each re-runs the whole leg; five of them are
    # scripted action-status cases and one is the layout-status case, none of which
    # the fake models) and are listed where they are declared in
    # `standard-node-consumers-self-test.py`. The real legs are the native audit's,
    # never this aggregate.
    bash script/test/standard-node-consumers.sh --self-test
    python3 script/test/standard-node-layout.py --self-test
    bash script/test/standard-node-policy.sh --self-test
    # The dsh filesystem module's authorization/publisher faults are not
    # exercised by the shell suites, so its unit table is its own gate. The
    # shared module carries the same boundary for all three consumers: its table
    # owns the consumer profiles, the bootstrap stage and the four-input
    # transaction's absent-destination and mode behaviour.
    python3 script/test/dsh-project.py
    python3 script/test/pnpm-project.py
    # The Pi/bridge preparation driver's ordering table (#52 C4): zero-manager
    # no-ops, refusal before pinning, publication last, and the maintainer
    # adoption reading its baseline from Git. Fake manager and fake contract;
    # no registry, no network.
    python3 script/test/pi-prepare-project.py
    node script/test/pnpm-inputs.mjs
    python3 script/test/opencode-probe.py
    python3 script/test/opencode-audit-tests.py
    python3 script/test/opencode-egress.py
    python3 script/test/render-released-agent-probe.py --self-test
    bash script/test/pnpm-defaults.sh --hermetic
    bash script/test/standard-image.sh --self-test
    bash script/test/example-layers.sh --self-test
    # The native Rust harness's own controls (unavailable daemon, interrupted
    # run, parent argument on every build) need no daemon, so they run here; its
    # native phases stay the evidence phase's work.
    bash script/test/rust-example.sh --self-test
    # The Go example's native harness controls (unavailable/non-native daemon,
    # interrupted run, inspected parent on every build, LSP client faults): no
    # daemon, so they belong here; its native phases are the evidence run's work.
    bash script/test/go-example.sh --self-test
    # Example-layer CI (#33): the event/diff selector against a scratch repository
    # and the cold-build life cycle against a fake docker, including the three
    # installers' URL diagnostics. Neither touches a daemon or the network.
    python3 script/ci/layer-changes.py --self-test
    bash script/test/layer-build.sh --self-test
    # Updater transaction and signal table (#41): the host-only writer's statuses.
    python3 script/test/chrome-mcp-upgrade.py
    # Parent-pin resolver/publisher table (#95): authenticated resolution,
    # mutation refusals and publication containment, all hermetic.
    python3 script/test/parent-pins.py
    # Repository base identity (#95): the committed manifest, the generator, the
    # in-build verifier and the copied extension default, all hermetic.
    python3 script/test/base-inputs.py
    # The network-request label contract (ADR 0014): grammar boundaries,
    # launcher-parity vectors, the strict source form and the ownership table.
    python3 script/test/network-requests-tests.py
    # The restricted-egress smoke's own harness (ADR 0014): the stream and
    # destination assertions and the whole runner against a fake Docker, so its
    # evidence, readiness and cleanup paths are covered without a daemon.
    bash script/test/network-requests-egress.sh --self-test
fi
# --- no embedded Python in shell sources -------------------------------------
# Python belongs in its own file, invoked as `python3 FILE`; see CODING_STANDARDS
# "Avoid embedding code". That includes containers, BuildKit gates and rendered
# guests: those need an explicit mount or a renderer source entry, never inline
# source. The walk is over the filesystem, so a new untracked .sh cannot escape
# it. It is lexical: aliases, computed commands and extensionless bodies still
# need the manual inventory review, so do not widen it into directory exemptions.
embedded_manifest=$(mktemp "${TMPDIR:-/tmp}/embedded-python.XXXXXX") ||
    { echo 'FAIL: cannot create the shell-source manifest for the embedded-Python gate' >&2; exit 1; }
trap 'rm -f "$embedded_manifest"' EXIT
# `target` is generated build scratch, not a maintained-source allowance. The
# Codex vendor snapshot used to carry an inline metadata parser; the committed pin
# replaced it, so there is no longer an exemption for it here.
#
# `examples/layers/*/helper/vendor` is a dependency's own source tree, not this
# repository's shell (ADR 0017): no build here runs it, none of it is delivered to
# an image, and every byte is authenticated by `script/test/example-helper-vendor.sh`
# against the module's pinned go.sum. Its `ci.sh` scripts are upstream's, so this
# gate's subject -- shell source this repository maintains -- excludes them.
if ! find images script examples -type f -name '*.sh' \
    ! -path '*/target/*' ! -path '*/helper/vendor/*' \
    -print0 >"$embedded_manifest"; then
    echo 'FAIL: cannot enumerate shell sources for the embedded-Python gate' >&2
    exit 1
fi
# Portable ERE alternatives, assembled as data and never eval'd: an interpreter
# reaching its source mode (-c or stdin) through its own option run, a
# `--entrypoint` interpreter argument, and a Python heredoc label or .py
# destination. Heredocs are spelled `[<][<]` so this definition cannot match
# itself.
#
# The interpreter name is a whole word, so quoting, command substitution and an
# option value (`--entrypoint=…`) are in scope. The option run is what keeps the
# gate honest: between the name and the source-mode token only option-shaped
# tokens, plus the options that take a separate value (-X dev, -W ignore), may
# appear. Any other token is an operand and ends the run, so a helper's own -c or
# stdin dash after `name FILE` is not inline source, and neither is a stray -c
# further along the same line. -c may carry attached program text (-c'pass',
# -cpass) and stdin may be fed by a redirect (-<program.py). Kept on purpose as
# residual gaps of a lexical gate, not a parser: a quoted option token, a
# combined short option (-Bc), a versioned name (python3.11), a bare `python`,
# a long option whose separate value is not -X/-W (--check-hash-based-pycs
# always), and a body assembled across lines all still pass.
embedded_option_run='([[:space:]]+(-[XW][[:space:]]+[^[:space:];|&]+|-[^[:space:];|&]*))*'
embedded_source_mode='[[:space:]]+(-c|-($|[[:space:]]|\\|<))'
embedded_pattern='(^|[^[:alnum:]_.-])(/usr/bin/|/usr/local/bin/)?python3'
embedded_pattern="$embedded_pattern$embedded_option_run$embedded_source_mode"
# docker runs the interpreter directly with the image reference as its operand,
# so the source-mode token sits after one argument here; the `--entrypoint`
# prefix makes that unambiguous, and a helper-script operand cannot hide behind
# it because the token has to be the image reference.
embedded_pattern="$embedded_pattern"'|(^|[[:space:]])--entrypoint(=|[[:space:]]+)(/usr/bin/|/usr/local/bin/)?python3([[:space:]]+[^[:space:];|&]+)?'
embedded_pattern="$embedded_pattern$embedded_source_mode"
embedded_pattern="$embedded_pattern"'|[<][<]-?[[:space:]]*['"'"'"]?[Pp][Yy][[:alnum:]_]*['"'"'"]?([[:space:]]|$)'
embedded_pattern="$embedded_pattern"'|[>][^<]*[.]py[^<]*[<][<]|[<][<][^>]*[>][^;]*[.]py'
embedded_found=false
while IFS= read -r -d '' script; do
    embedded_hits=
    if embedded_hits=$(grep -nE -e "$embedded_pattern" -- "$script"); then
        :
    else
        status=$?
        [ "$status" -eq 1 ] ||
            { echo "FAIL: embedded-Python search failed for $script (grep status $status)" >&2; exit 1; }
        embedded_hits=
    fi
    [ -n "$embedded_hits" ] || continue
    # A full-line shell comment cannot execute a body; drop those lines only.
    embedded_code=
    if embedded_code=$(printf '%s\n' "$embedded_hits" | grep -vE -e '^[0-9]+:[[:space:]]*#'); then
        :
    else
        status=$?
        [ "$status" -eq 1 ] ||
            { echo "FAIL: embedded-Python comment filter failed for $script (grep status $status)" >&2; exit 1; }
        embedded_code=
    fi
    [ -n "$embedded_code" ] || continue
    printf '%s\n' "$embedded_code" | sed -e "s|^|$script:|"
    embedded_found=true
done <"$embedded_manifest"
if [ "$embedded_found" = true ]; then
    echo 'FAIL: embedded Python candidate in shell source; move Python to a sibling .py and invoke python3 FILE (preserve container/guest delivery). Codex vendor changes require the reviewed vendor update procedure.' >&2
    exit 1
fi
# Syntax follows the script's interpreter; upstream snapshots are provenance.
while IFS= read -r -d '' script; do
    case "$(head -n 1 "$script")" in
        *bash*) bash -n "$script" ;;
        *) "$posix_sh" -n "$script" ;;
    esac
    # SC2016 in the byte-preserved Claude seed JS is inherited informational
    # literal interpolation, not a warning; don't rewrite reviewed payloads.
    shellcheck --severity=warning "$script"
done < <(find images script examples -type f \( -name '*.sh' -o -name hello-image \) ! -name '*.upstream.sh' ! -path '*/target/*' ! -path '*/helper/vendor/*' -print0)
# --- self-location -----------------------------------------------------------
# Every maintained shell source resolves its own directory with `dirname`, which
# answers `.` for a bare file name: `${BASH_SOURCE[0]%/*}` keeps the file name
# instead, so `cd` fails when a script is invoked by name from its own directory.
# A full-line comment may name the idiom (images/build.sh explains it); code may
# not use it. Vendor snapshots are provenance bytes and are never re-spelled.
if self_location_hits=$(grep -rn -e 'BASH_SOURCE\[0\]%/\*' \
    --include='*.sh' --exclude='*.upstream.sh' --exclude-dir='target' \
    images script examples); then
    if self_location_code=$(printf '%s\n' "$self_location_hits" | grep -vE -e ':[0-9]+:[[:space:]]*#'); then
        :
    else
        status=$?
        [ "$status" -eq 1 ] || { echo "FAIL: self-location comment filter failed (grep status $status)" >&2; exit 1; }
        self_location_code=
    fi
    if [ -n "$self_location_code" ]; then
        printf '%s\n' "$self_location_code" >&2
        printf '%s\n' 'FAIL: a slash-less invocation keeps the file name, so this expansion cannot name a directory: resolve with $(dirname "${BASH_SOURCE[0]}") instead' >&2
        exit 1
    fi
else
    status=$?
    [ "$status" -eq 1 ] || { echo "FAIL: self-location search failed (grep status $status)" >&2; exit 1; }
fi
# The rule exercised rather than read: a script invoked by name from its own
# directory reaches the usage path that its self-location gates.
(cd script/build && bash agent-versions.sh --help >/dev/null)
bash script/test/example-layers.sh
# SELF_TEST_CASES in script/test/example-layers.sh is the one count. A Markdown
# line that names the script with a case count must state that same number:
# #346 removed the stale prose counts because nothing checked them, and this
# gate refuses a reintroduced count that disagrees (#239).
self_test_cases=$(sed -n 's/^SELF_TEST_CASES=\([0-9][0-9]*\)$/\1/p' script/test/example-layers.sh)
[ -n "$self_test_cases" ] || {
    echo 'FAIL: cannot read SELF_TEST_CASES from script/test/example-layers.sh' >&2
    exit 1
}
if example_layers_doc_hits=$(git grep -n -I -e 'script/test/example-layers.sh' -- '*.md'); then
    while IFS= read -r hit; do
        doc=${hit%%:*}
        rest=${hit#*:}
        line=${rest%%:*}
        text=${rest#*:}
        if doc_counts=$(printf '%s\n' "$text" | grep -oE '[0-9]+( self-test)? cases'); then
            while IFS= read -r doc_count; do
                stated=${doc_count%% *}
                if [ "$stated" != "$self_test_cases" ]; then
                    echo "FAIL: $doc:$line names script/test/example-layers.sh with $stated cases; SELF_TEST_CASES is $self_test_cases" >&2
                    exit 1
                fi
            done <<< "$doc_counts"
        fi
    done <<< "$example_layers_doc_hits"
else
    status=$?
    [ "$status" -eq 1 ] || { echo "FAIL: Markdown search for example-layers.sh counts failed (git grep status $status)" >&2; exit 1; }
fi
# Runtime network-request labels (ADR 0014): the key scheme, the value grammar
# and the one-owner rule are static facts about the recipes, so --guard-only
# still refuses a bad label without Docker.
python3 script/test/network_requests.py check-sources
# The Chrome container checks assert subprocess status separately from the text
# they match; these stand-in producers prove that, without Docker.
"$posix_sh" script/test/fixtures/chrome-example/checks.sh self-test
# The chrome-devtools-mcp helper's runtime-override refusal, on the host: the
# helper's own `resolve` verb against the real script, so the pair y16/y17 keep for
# the container is also held here where no daemon is needed (#343).
bash script/test/chrome-devtools-mcp-self-test.sh
python3 "$ROOT/script/test/contracts-python.py"
# The migration ledger is a generated record: regenerate it in memory and fail on
# any drift. Fast and offline, but it reads the baseline and migration commit
# objects, so CI needs the full history (contracts.yml checks out with
# fetch-depth: 0).
node script/test/pnpm-migration-ledger.mjs --check
# That gate is only a gate if a checkout without those objects says so. A shallow
# clone (a missing `fetch-depth: 0`) and a clone whose historical source is gone
# must both fail loudly instead of reporting a match they never read.
python3 script/test/pnpm-migration-ledger.py
for source in script/test/pnpm-lock-inputs.mjs \
    script/test/pnpm-migration-ledger.mjs \
    images/tools/dsh/check-runtime.mjs \
    script/test/fixtures/dsh/oracle.mjs \
    script/test/fixtures/dsh/bin.js \
    script/test/fixtures/dsh/strip-cordis-overrides.mjs \
    images/tools/opencode/check-claude-runtime.mjs images/tools/opencode/check-claude-payload.mjs images/tools/opencode/plugins/check-lock.mjs \
    images/tools/opencode/plugins/pin-pnpm-inputs.mjs \
    images/tools/opencode/plugins/index.js \
    images/tools/pi/extensions/agent-vm-codex.js \
    images/tools/pi/extensions/guest-credential-warning.js \
    script/test/fixtures/pi-codex/oracle.mjs script/test/pi-codex-read.mjs \
    script/test/fixtures/pi-codex/registration-probe.js \
    script/test/fixtures/chrome-example/mcp-probe.mjs; do
    node --check "$source"
done
(cd script/test/image-sources && cargo test --locked && cargo fmt --check && cargo clippy --locked --all-targets -- -D warnings)
actionlint .github/workflows/example-layers.yml .github/workflows/contracts.yml .github/workflows/build-local.yml .github/workflows/installer-network.yml .github/workflows/release-standard.yml .github/workflows/release-rehearsal.yml .github/workflows/release-transports.yml .github/workflows/verify-release-boot.yml
echo 'image contracts passed'
