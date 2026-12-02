#!/usr/bin/env bash
# The frozen differential's driver, written for #267 and retired with it.
#
# It runs the same two suites under one outer environment, so a difference a
# reader sees is a difference in what the suites do and not in what the shell
# handed them:
#
#   --freeze   the unmodified Python suite, recorded twice; the second run must
#              reproduce the first cell for cell. The first run's normalised
#              cells become testdata/baseline.jsonl, and its subject digests
#              become testdata/manifest.json.
#   --check    the Python suite again (it must reproduce the committed baseline
#              byte for byte), then the Go suite for --count rotations, each of
#              which must match all 88 cells. This is the gate.
#   --partial  one family's Go cases, compared against the cells they made. It
#              is development mode, and it says in its own line that it is not a
#              gate.
#
# Two artefacts, both scratch, and for one reason: a check must not write a tracked
# file. `--freeze` writes the baseline and the manifest it is given; `--check` writes
# both under the scratch directory and only *compares* the baseline with the committed
# one, because a command whose name says "check" and whose effect is to rewrite the
# recorded measurement is the same class as a test that writes into the source tree.
# (It did, once, which is why this is written down.)
#
# The pinned PATH below is part of the recorded environment -- the header carries it --
# so changing this list changes the baseline and means a re-freeze, deliberately.
#
# Nothing here decides what "the same" means: the census, the normaliser and the
# comparator are packages with their own controls.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
command=${1:-}
case "$command" in
  --freeze|--check|--partial) shift ;;
  *)
    printf 'usage: %s --freeze | --check [--count N] | --partial REGEXP\n' "$(basename "$0")" >&2
    exit 2
    ;;
esac

count=1
selection=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --count) count=$2; shift 2 ;;
    --count=*) count=${1#--count=}; shift ;;
    *) selection=$1; shift ;;
  esac
done
if [ "$command" = --partial ] && [ -z "$selection" ]; then
  printf '%s: --partial needs the -run pattern of the family it compares\n' "$(basename "$0")" >&2
  exit 2
fi
if [ "$command" = --check ] && [ -n "$selection" ]; then
  printf '%s: --check compares every rotation; use --partial for one family\n' "$(basename "$0")" >&2
  exit 2
fi

scratch=$(mktemp -d "${TMPDIR:-/tmp}/dshupgrade-differential.")
# A failed run keeps its records, so the failure can be diagnosed from what the
# recorder actually wrote rather than from a re-run.
status=0
trap 'status=$?; if [ "$status" -eq 0 ] && [ "${DSHUPGRADE_KEEP_RECORDS:-}" = "" ]; then rm -rf "$scratch"; else printf "%s: records kept in %s\n" "$(basename "$0")" "$scratch" >&2; fi' EXIT

tool="$scratch/dshupgrade-differential"
# The census the recorder calls is this binary, so both sides of the comparison
# use one census implementation.
GOFLAGS=-mod=vendor GOTOOLCHAIN=go1.27.3 go -C "$root" build -o "$tool" \
  ./script/test/pinsuite/dshupgrade/differential/cmd/dshupgrade-differential

# The two programs the subject is composed of: the fixture writer the suites put
# on PATH, and the composed helper every case runs. Building them here, once,
# before any case exists, is also what keeps the `go` fixture out of the way.
writer=$(bash "$root/script/build/avm-pin.sh" --fixture)
context=$(bash "$root/script/build/recipe-contract.sh" --native)
if [ ! -x "$writer" ] || [ ! -x "$context/out/recipe-contract" ]; then
  printf '%s: the fixture writer and the composed helper did not build\n' "$(basename "$0")" >&2
  exit 1
fi

# One outer environment for both sides. `env -i` is the point: a variable of the
# developer's shell must not reach one suite and not the other, because the
# environment delta is compared. The proxies point at a closed port so a product
# fetch reached by a mistake fails closed instead of leaving the host.
# The PATH both sides run under is pinned to the directories of the tools they
# need, not inherited from the developer's shell. `env -i` says a variable of the
# shell must not reach the suites, and PATH was the exception: the committed
# baseline would otherwise record whichever PATH the recording shell happened to
# have, and every later comparison would differ on it. A tool that is missing is a
# refusal here, before any suite runs.
pinned=
for required in bash python3 node jq timeout ps sleep go; do
  found=$(command -v "$required") || {
    printf '%s: %s is required by the differential\n' "$(basename "$0")" "$required" >&2
    exit 1
  }
  pinned="$pinned:$(dirname "$found")"
done
# The standard directories are included unconditionally: the writer's own script
# runs dirname, sort and paste, and a PATH built only from the tools this driver
# names would not have them.
pinned=$(printf '%s' "${pinned#:}:/usr/bin:/bin:/usr/sbin:/sbin" | tr ':' '\n' | sort -u | paste -sd: -)

outer=(
  env -i
  "PATH=$pinned"
  "HOME=$scratch/home"
  "TMPDIR=$scratch/tmp"
  "LC_ALL=C.UTF-8"
  "GOFLAGS=-mod=vendor"
  "GOTOOLCHAIN=go1.27.3"
  "GOCACHE=$(go env GOCACHE)"
  "GOMODCACHE=$(go env GOMODCACHE)"
  "GOPATH=$(go env GOPATH)"
  "RECIPE_CONTRACT_CONTEXT=$context"
  "AGENT_VM_DSHUPGRADE_OUTER_PATH=$pinned"
  "HTTPS_PROXY=http://127.0.0.1:9"
  "HTTP_PROXY=http://127.0.0.1:9"
  "ALL_PROXY=http://127.0.0.1:9"
)
mkdir -p "$scratch/home" "$scratch/tmp"

record_python() {
  # $1 is the destination. cwd is the repository root, as the suite expects.
  "${outer[@]}" python3 "$root/script/test/dsh-upgrade-differential.py" --out "$1" --census "$tool"
}

record_go() {
  # $1 is the record prefix; the suite writes one file per rotation.
  local prefix=$1
  shift
  "${outer[@]}" \
    "AGENT_VM_DSHUPGRADE_RECORD=$prefix" \
    ${partial_acknowledgement:+AGENT_VM_DSHUPGRADE_ALLOW_PARTIAL_RUN=1} \
    go -C "$root" test -count="$count" -timeout 30m "$@" ./script/test/pinsuite/dshupgrade
}

baseline="$root/script/test/pinsuite/dshupgrade/differential/testdata/baseline.jsonl"
manifest="$root/script/test/pinsuite/dshupgrade/differential/testdata/manifest.json"

case "$command" in
  --freeze)
    record_python "$scratch/python-1.jsonl"
    # The determinism check: the second run must reproduce the first cell for
    # cell. A difference is refused, never widened away.
    record_python "$scratch/python-2.jsonl"
    "$tool" freeze --root "$root" \
      --records "$scratch/python-1.jsonl" --again "$scratch/python-2.jsonl" \
      --baseline "$baseline" --manifest "$manifest"
    ;;
  --check)
    record_python "$scratch/python.jsonl"
    # freeze writes a manifest beside the baseline it just wrote, so `--check` gives
    # it a scratch manifest: a check must not rewrite the committed one. (It did, once,
    # which is how this line was found.)
    "$tool" freeze --root "$root" --records "$scratch/python.jsonl" \
      --baseline "$scratch/baseline.jsonl" --manifest "$scratch/manifest.json"
    # Reproducibility: the recorder must re-take the committed baseline byte for
    # byte before the Go side is compared, so a Go match is a match against the
    # bytes that were recorded and reviewed.
    if ! cmp -s "$scratch/baseline.jsonl" "$baseline"; then
      printf '%s: the recorder did not reproduce testdata/baseline.jsonl\n' "$(basename "$0")" >&2
      diff -u "$baseline" "$scratch/baseline.jsonl" >&2 || true
      exit 1
    fi
    partial_acknowledgement=''
    record_go "$scratch/go"
    arguments=(--root "$root" --baseline "$baseline" --manifest "$manifest")
    for rotation in $(seq 1 "$count"); do
      arguments+=(--records "$scratch/go-$rotation.jsonl")
    done
    "$tool" compare "${arguments[@]}"
    ;;
  --partial)
    if [ "${AGENT_VM_DSHUPGRADE_DIFFERENTIAL_PARTIAL:-}" != 1 ]; then
      printf '%s: --partial is not a gate; set AGENT_VM_DSHUPGRADE_DIFFERENTIAL_PARTIAL=1 to compare one family\n' "$(basename "$0")" >&2
      exit 2
    fi
    partial_acknowledgement=1
    record_go "$scratch/go" -run "$selection"
    "$tool" compare --root "$root" --baseline "$baseline" --manifest "$manifest" \
      --records "$scratch/go-1.jsonl" --partial
    ;;
esac
