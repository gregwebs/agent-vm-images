# Contributing

This repository owns image sources, not launcher releases. Read the
[ownership manifest](docs/image-source-ownership.md) and
[installer trust boundaries](images/tools/README.md). No agent-vm workspace
version bump, Rust application build, submodule or launcher packaging is needed.

## Conventions

- Bash uses `set -euo pipefail`; POSIX installers use `set -eu`. Host scripts
  must work with macOS Bash 3.2. Invoke scripts according to their shebang.
- Preserve subprocess errors. Required-agent failure must never produce a healthy
  degraded standard image. Low-level classified-failure tests are audit fidelity,
  not a production bypass.
- Keep canonical docs linked from README, comments about invariants/reasons and
  multi-paragraph Why / How commits.
- Clean only invocation-owned scratch paths, containers and fixture tags. Never
  prune tagged images or volumes to get tests passing; no pruning in build
  helpers or audits. CI's explicit unused SDK cleanup is disposable-runner only.
- Review exact pins, integrity/lock diffs, vendor licenses/provenance and modes.
  No `curl | shell` replacement or automatic latest lookup during builds/CI.
  External parents are digest-pinned, and the local-base consumers
  (`images/standard/Dockerfile`, `examples/base-extension/Dockerfile`) are bound
  to `images/base-inputs.sha256`, the committed list of the sources the base is
  built from. Editing a listed input, or adding one, requires regenerating that
  manifest and the extension's `AGENT_VM_BASE_IDENTITY` default with
  `bash script/build/base-inputs.sh --write` before either consumer builds; a
  build only verifies the committed bytes. See
  [image input policy](docs/image-input-policy.md#repository-base-identity-a-committed-input-manifest)
  and [the ADR](docs/adr/0005-repository-base-identity.md).
  The `go-dev` example builds gopls from a
  [reviewed module closure](docs/image-input-policy.md#the-go-examples-gopls-closure):
  a wrapper module, both checksum kinds for every selected module, the reviewed
  notice files and a dated `pin.json` determination, verified before one
  `-mod=readonly` build whose binary must report exactly that selection. Its
  writer is the only way to move the graph or the sums
  ([ADR 0008](docs/adr/0008-go-example-gopls-closure.md)).
  Official Debian apt packages may float with normal apt authentication;
  optional plugins stay with [#101](https://github.com/gregwebs/agent-vm-images/issues/101).
  The `rust-dev` example installs Rust from a
  [reviewed closure](docs/image-input-policy.md#the-rust-examples-toolchain-closure):
  exact `rustup-init` per architecture, the signed channel manifest and the hash
  and detached signature of every selected archive, verified before anything
  executes. Its `rustup-init` hash-only exception is dated and scoped in
  `examples/layers/rust-dev/data/rust-toolchain/pin.json` and is only renewed by a
  reviewer ([ADR 0007](docs/adr/0007-rust-example-toolchain-pins.md)).
  Node and the GitHub CLI are
  [pinned release artifacts](docs/image-input-policy.md#pinned-third-party-release-artifacts):
  exact upstream archives whose per-architecture SHA-256, evidence files and
  version labels are committed, installed by `images/install-artifact.sh` and
  refreshed only by `script/dev/pin-artifact.sh` (see
  [ADR 0006](docs/adr/0006-third-party-artifact-pins.md)). This is a
  pinned-parent boundary, not byte-reproducible distro construction. The base
  build verifies the Debian baseline with `images/apt-policy/check-sources.sh`
  both before and after the package steps, `images/parent-pins.json`
  `apt_open_gaps` is a closed empty record, and any apt source or key
  installation written in a spelling the image-source gate knows (`/etc/apt`
  with any suffix, `sources.list`, `.sources`, `Signed-By`, `trusted.gpg`, the
  keyring directories, `URIs:`, `Types: deb`, `Dir::Etc`, `apt-config`, the
  NodeSource and GitHub CLI marks), a downloaded script piped into a shell, or
  `nodejs`/`npm`/`gh` through apt fails it.
- Changing what software a component installs, or its defaults, means reviewing
  its runtime network requests: the `org.agent-vm.network-requests.*` label in
  the same Dockerfile
  ([ADR 0014](docs/adr/0014-image-network-requests.md)).
  `python3 script/test/network_requests.py check-sources` is part of
  `contracts.sh` and checks the form, the grammar and the owner of every label,
  never whether the value is still true. Only a host contacted by an **exercised
  fixture command** shows up as `DENY connect-unlisted` in an example layer's
  egress smoke, and only `rust-dev` and `go-dev` have one; a base or agent install
  has no runtime fixture at all. Every other change is caught by review or not at
  all.
- `CODING_STANDARDS.md` is generated from the shared standards and stays
  unchanged. Its immutable-input rule applies here with exactly one exception:
  packages from official Debian apt repositories, with the reviewed policy in
  `images/apt-policy/` and normal apt authentication retained. That exception
  does not cover parent images, other apt repositories or plugins.

## Release-artifact maintenance

Node and the GitHub CLI come from committed release archives. Only
`script/dev/pin-artifact.sh` (`avm-pin artifact`, compiled on first use) writes
their pins, evidence and labels, on a maintainer host (it refuses
`GITHUB_ACTIONS=true`):

```bash
script/dev/pin-artifact.sh --artifact node --version 22.23.5
script/dev/pin-artifact.sh --artifact gh --version 2.104.0
script/dev/pin-artifact.sh --check
```

It resolves both architectures, verifies every piece of evidence (the Node
manifest signature against the committed release key, or `gh attestation
download` plus `gh attestation verify` under the pinned policy for the GitHub
CLI, which needs your `gh` login) and only then publishes
`images/artifacts/<name>.json`, its evidence files and the
`org.agent-vm.version.<name>` label as one transaction. A partial upstream
failure leaves the committed files byte-identical; status `3` means the rollback
was incomplete and prints the work directory to recover. It never commits and
never adopts a newer version by itself. Because `artifacts/` and
`install-artifact.sh` are base inputs, finish with:

```bash
bash script/build/base-inputs.sh --write
bash script/test/artifact-pins.sh
go test ./script/test/pinsuite/...                # the writer's own fault cases
bash images/build.sh base    # then: bash script/test/node-toolchain.sh agent-vm-base:local --platform linux/arm64
```

## Rust example toolchain maintenance

Only `script/dev/upgrade-rust-toolchain.sh` writes
`examples/layers/rust-dev/data/rust-toolchain/` and the example's
`ARG RUST_TOOLCHAIN` assertion, on a maintainer host (it refuses
`GITHUB_ACTIONS=true`; `--check` stays usable offline). Staging is `avm-pin
rust-toolchain`, so the script compiles the writer from `cmd/avm-pin` in a checkout:

```bash
bash script/dev/upgrade-rust-toolchain.sh 1.100.1 --rustup 1.28.2 \
  --key /absolute/reviewed/rust-key.gpg.ascii \
  --review-bootstrap-exception "$(date -u +%F)" --reviewer gregwebs
bash script/dev/upgrade-rust-toolchain.sh 1.100.1    # expected: unchanged
bash script/dev/upgrade-rust-toolchain.sh --check   # offline verification
python3 script/test/rust-toolchain-pins.py
go test ./script/test/pinsuite/rustmaintenance
bash script/test/example-layers.sh --self-test
bash script/test/rust-example.sh --self-test          # harness controls, no daemon
```

`--rustup`, `--key` and the exception review are first-adoption arguments; later
bumps retain the committed rustup version, key and exception. The run downloads
and authenticates the entire two-architecture closure (both bootstraps, both
manifests' six archives each, all signatures) without executing the foreign
bootstrap and publishes the pin, evidence and Dockerfile assertion as one
transaction. An incomplete download, refused endpoint or bad signature leaves the
committed files byte-identical. A changed bootstrap identity prints
`hash-only bootstrap exception requires renewed review`: review the old/new
identity, then pass the review date and reviewer explicitly. Never hand-edit a pin
or renew the date to clear a failure. Status `3` means an undecided rollback:
recover the retained directory before further edits, builds or commits.

Builds and guests never run the writer. The image exports
`RUSTUP_AUTO_INSTALL=0` and disables rustup's automatic installation and
self-update, so an ordinary `cargo`/`rustc`/`clippy`/`fmt` invocation that needs
an absent toolchain, tool or target fails locally instead of downloading one; a
project `rust-toolchain.toml` that only *declares* extra items may still build.
Native evidence for both architectures comes from
`bash script/test/rust-example.sh --platform linux/arm64|linux/amd64` on a
native daemon. CI runs a cold build of the layer on both architectures (see
[Example images](docs/image-source-ownership.md#example-images-exampleslayers)),
not this suite.

## Go example gopls maintenance

Only the gopls writer -- `avm-pin gopls-upgrade`, reached through
`script/dev/upgrade-gopls.sh` -- writes `examples/layers/go-dev/data/gopls-closure/`
and the example's `ARG GOPLS_VERSION` assertion, on a maintainer host (it refuses
`GITHUB_ACTIONS=true`; `--check` stays usable offline):

```bash
bash script/dev/upgrade-gopls.sh v0.23.0 \
  --review-determination YYYY-MM-DD --reviewer NAME   # the day a human reviewed it
bash script/dev/upgrade-gopls.sh v0.23.0    # expected: unchanged
bash script/dev/upgrade-gopls.sh --check    # offline verification
go test -count=1 ./script/test/pinsuite/goplspins
go test -count=1 ./script/test/pinsuite/goplsmaintenance
GOPLS_STAGE_SAME_RELEASE=1 go test -count=1 ./script/test/pinsuite/goplsstage   # the real release, frozen trees
bash script/test/example-layers.sh --self-test
bash script/test/go-example.sh --self-test           # harness controls, no daemon
```

Staging is `avm-pin gopls stage` since #252 and publication is
`avm-pin gopls-upgrade` since #253: `script/dev/upgrade-gopls.sh` locates that
writer and hands the run to it, and the Python engine it used to source is no longer
on this path. The staging verb alone (it writes a candidate directory and publishes
nothing):

```bash
go build -o target/avm-pin-bin/avm-pin ./cmd/avm-pin
target/avm-pin-bin/avm-pin gopls stage --gopls v0.23.0 --go 1.27.3 \
  --current examples/layers/go-dev/data/gopls-closure \
  --out /abs/new/dir --dockerfile "$PWD/examples/layers/go-dev/Dockerfile"
target/avm-pin-bin/avm-pin gopls check examples/layers/go-dev/data/gopls-closure
target/avm-pin-bin/avm-pin gopls current examples/layers/go-dev/data/gopls-closure
target/avm-pin-bin/avm-pin gopls compare PROPOSAL_DIR STAGED_DIR
```

Prerequisites: host `go` >= 1.24 and network access; the writer re-runs the staging
with the layer's pinned Go (`GOTOOLCHAIN=go<GO_VERSION>`, asserted), so `--go` is
never a free choice. No Python is involved in a writer run. The staging rules are
the layer's own `closure` package, which the image compiles too, so the maintainer's
writer and the image's installer cannot disagree; `script/test/pinsuite/goplsstage`
held the Go staging verb and the Python stager (a host-only oracle until #254 deleted
it) to each other over the synthetic fixture, and `GOPLS_STAGE_SAME_RELEASE=1` repeats that
comparison on the reviewed release with the real proxy. The staged trees are frozen in
`frozen-stage.json`, recorded on the last date both programs existed. The run regenerates the module graph
and sums through the checksum database, cross-builds both Linux targets from the
staged files with `GOPROXY=off`, and publishes the five closure files plus the
Dockerfile assertion as one transaction. A changed root, sum set, notice layout,
signature inventory or policy prints `module-channel determination requires renewed
review`: review the printed proposal (the refusal also retains it outside the
checkout, and `--proposal DIR` binds a later approval to exactly those bytes), then
pass the date of that review and the reviewer explicitly. Never hand-edit a pin or
renew the date to clear a failure. Status `3` means an undecided rollback: recover
the retained directory before further edits, builds or commits.

A Go bump is not cosmetic: `pin.json.go` is checked against `ARG GO_VERSION`, and
the helper's reviewed Linux build-settings allowlist is version-specific, so a new
compiler needs a deliberate code/ADR change and a renewed review. The
carry predicate for an unchanged scope still exists and is unit-tested; it cannot
be used to adopt a new compiler automatically.

Builds and guests never run the writer. `CGO_ENABLED=0` applies to gopls only (the
guest keeps `build-essential` for cgo and `-race`), and `GOTOOLCHAIN=local` bounds
first use: a project asking for a newer toolchain fails locally instead of
downloading one. A guest's own `go get`/`go install`/dependency resolution is
outside the guarantee.

**Scope note.** AC3 is delivered closure-scoped: retained-archive authentication
(the Go `.asc`, golangci-lint attestations) and a per-module VCS signer/zip-binding
policy are https://github.com/gregwebs/agent-vm-images/issues/115. The
image-source helper-inventory gate is broken today
(https://github.com/gregwebs/agent-vm-images/issues/116), so a green `cargo test`
does **not** certify this helper — do not cite it as coverage.

Native evidence for both architectures comes from
`bash script/test/go-example.sh --platform linux/arm64|linux/amd64 --no-cache` on a
native daemon. CI runs a cold build of the layer on both architectures (see
[Example images](docs/image-source-ownership.md#example-images-exampleslayers)),
not this suite.

## Parent-pin maintenance

Only `script/dev/refresh-parent-pins.sh` writes parent pins, on a maintainer host
(the script refuses `GITHUB_ACTIONS=true`). Builds never resolve a parent:

```bash
bash script/dev/refresh-parent-pins.sh debian
bash script/dev/refresh-parent-pins.sh standard-release X.Y.Z
go test ./script/test/pinsuite/parentpins
go test ./script/test/pinsuite/baseinputs
```

A parent-layer fix — including a `ca-certificates` revision or a withdrawn CA
root — needs a reviewed refresh and a rebuild of both products; rebuilding alone
keeps the frozen parent, and a floating `apt-get install` needs cache
invalidation (`--no-cache`) to requery the archive. Never add `apt-get upgrade`.
A refresh that moves a local parent also republishes `images/base-inputs.sha256`
and the extension default, because a listed input moved; review both files in the
diff, and run `bash script/build/base-inputs.sh --check` after committing.

The first adoption was `--bootstrap` (the manifest and extension default are
adopted separately with `bash script/build/base-inputs.sh --write`). A refresh
prints old/new references, per-platform digests and provenance, and the apt
policy diff, then publishes the inventory, the affected recipes, the extracted
Debian baseline and — for a local parent — the base-input manifest and extension
default in one transaction. Status 3 means an undecided or incomplete rollback: `recovery.json`
and the numbered backups are retained and must be recovered from before further
work. A changed hash-only exception digest prints
`hash-only exception requires renewed review`; re-date it in the diff before
merging. Policy and the exact exception language: [image input policy](docs/image-input-policy.md).

## Selection ownership and maintenance

`images/standard/Dockerfile` owns nine selection labels; base owns pnpm via
`images/pnpm/pin.json` and a mirrored literal base label. Its deprecated standard
AGENT_VERSION_PNPM is a compatibility assertion only (empty/equal accepted).
Four exact nonempty installer defaults reference ARGs; dsh, Pi, the bridge and
OpenCode-plugin empty/equal slots reuse committed manifest/lock bytes. Literal label fallbacks
mirror manifests. Labels record selection, not health. Unrelated slots/locks
must not change when one owner is bumped.

Every floating selection is cooled by seven days
(`AGENT_VM_RELEASE_COOLDOWN_DAYS` in `script/build/npm-pin.sh`, ADR 0018): the
`latest` default of `agent-versions.sh`, the no-VERSION default of every
`upgrade-*.sh`, and dsh's empty-version resolution adopt the newest release that
has been published for at least that long. An explicit exact VERSION is a
reviewed selection and is not cooled. agy is the one exemption: its updater
manifest names only the current release and its writer refuses any other
selection. Codex and claude keep their own release channel as the ceiling (the
GitHub release and the native channel); npm supplies the publish dates.

```bash
bash script/build/agent-versions.sh --write
# upgrade-dsh.sh is a locator: it builds/execs `avm-pin dsh-upgrade`, which owns the policy.
bash images/tools/dsh/upgrade-dsh.sh VERSION --pnpm 11.11.0
bash images/tools/pi/upgrade-pi.sh VERSION
bash images/tools/pi/bridge/upgrade-bridge.sh VERSION
bash images/tools/opencode/plugins/upgrade-plugins.sh VERSION # requires pnpm 11.11.0
bash script/test/contracts.sh
# Review central Dockerfile, relevant JSON/lock diff and vendor provenance.
bash images/build.sh base   # rebuild changed base before standard
bash images/build.sh standard
bash script/test/standard-image.sh agent-vm-base:local agent-vm-standard:local
bash script/test/pi-runtime.sh agent-vm-base:local agent-vm-standard:local
bash script/test/opencode-runtime.sh agent-vm-base:local agent-vm-standard:local
# Focused Pi/bridge evidence on a disposable base (diagnostic locally; clean
# proposed-SHA native CI is the acceptance record). Serial, never parallel.
bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer pi --platform linux/arm64
bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer pi --version 0.87.0 --platform linux/arm64
bash script/test/standard-node-policy.sh agent-vm-base:local --consumer pi --platform linux/arm64
bash script/test/standard-node-policy.sh agent-vm-base:local --consumer bridge --platform linux/arm64
python3 script/test/standard-node-layout.py --consumer pi --root /extracted --platform linux/arm64
```

The independent oracle (`standard-node-layout.py --consumer dsh|pi|bridge`) reads
an extracted virtual root and knows nothing about the build's own success
markers; `--archive-inventories FILE` additionally compares installed bytes with
pre-run, independently authenticated tarball inventories. **No caller passes it:**
`standard-image.sh` runs the oracle for every consumer after extraction
*without* `--archive-inventories`, and so do the focused Pi/bridge legs, so no
cold leg compares the installed tree with an independently authored per-package
inventory -- the 6/6 and 5/5 byte proofs and the shrinkwrap comparison carry that
claim, and the oracle's inventory path is exercised only by its own self-test
vectors. Capacity limits are measured,
not assumed: focused cold installs are serial, the local base carries no revision
attestation, and only clean native amd64+arm64 CI at the proposed SHA is
acceptance.

pnpm updates require reviewed exact URL, equivalent SHA-512/SRI and freshly
extracted pristine-bundle SHA-256 together; never refresh checksums automatically.
See [base pnpm maintenance](images/pnpm/README.md) and
[runtime defaults](docs/node-package-defaults.md). dsh `--pnpm` and
`AGENT_VERSION_PNPM` accept only empty or the reviewed base pin, never an
independent version or dist-tag; see [dsh maintenance](#dsh-maintenance-and-graph-freeze).

The pnpm harnesses are Go. `go test ./script/test/pinsuite/installpnpm` runs the
bootstrap's fifteen hermetic cases against `images/install-pnpm.sh` through the
`pnpm-bootstrap --fixture-archive ABSOLUTE_PATH` seam.
`bash script/test/pnpm-runtime.sh BASE [STANDARD] [--platform linux/ARCH]`
compiles `avm-test pnpm-runtime` for the image and mounts it read-only with the
checkout; the image receives no recipe-contract helper and the matrix runs no
Python. Its fixture logic has unit tests in
`go test ./script/test/pinsuite/pnpmruntime`.

The bumper resolves/validates all five upstream values (codex, opencode, claude,
copilot, agy) before staging anything, then publishes in three ordered
transactions: agy's closure and ARG first, then Claude's closure and ARG, then
Codex's closure with the three remaining staged ARG edits. The four values other
than agy are cooled by seven days (ADR 0018); agy follows its updater manifest.
agy goes first because
its likeliest failure then leaves every file untouched. Claude goes before Codex
because Codex stages from the Dockerfile Claude has already published and refuses
a staged Claude ARG difference. A failure after a closure has landed leaves it
committed, and the bumper's error output names every closure that landed and the
`selections.tsv` edit each one needs. Explicit developer latest queries are
permitted; the bumper refuses GitHub Actions. Builds consume committed selections
and never call bump scripts. Lock upgrades retain dsh graph-freeze review
(retained records and sandbox reachability, not npm locations).

Pi and the bridge publish **four** pnpm inputs plus the one central label per
bump, in one transaction each, and they run **sequentially** (Pi, then bridge,
each rereading the current Dockerfile; never two bumpers against one stale
preimage). A Pi bump additionally reviews the selected archive's route (does the
authenticated tarball carry `npm-shrinkwrap.json`?), the complete
identity/SRI/edge/optional/peer delta, the reviewed family shape for the new
selection, the per-version dispatch list and the sibling byte expectations — see
[ADR 0011](docs/adr/0011-pi-selected-shrinkwrap.md) and
`images/tools/pi/README.md`. A new lifecycle-script dependency, a new exact trust
exception, a new missing-SRI sibling shape or a shrinkwrap-to-pnpm delta outside
the reviewed three is a **stop and review**, never an automatic allowlist.
Preparation status 1 restores and fails, 2 is usage, 3 is an incomplete rollback:
on 3 stop, keep the scratch and recover from the printed path before any further
edit, build or commit.

Each of those four upgrades stages as before and then ends in `exec avm-pin publish`
(`script/build/avm-pin.sh` prints the writer's absolute path; a checkout builds it,
a tree without `cmd/avm-pin` takes PATH's). The scratch is handed over with a marker file
and `--owner-token` (`script/build/publication-handover.sh`), so the publisher removes
only a directory whose handover it can prove; one it cannot prove is reported and left in
place, on success and on failure alike. One Go process therefore owns every
publication window from the first backup to the exit, and the statuses are the shared
owner's, not the shell's: `0` published — the pinned line and the Next block are the
publisher's report and print only then — `1` failed with the sources unchanged or
fully restored, `2` usage, `3` undecided or an incomplete rollback (the publisher's
work directory and the invocation scratch are printed absolutely; stop and recover
before any further edit, build or commit), `128+N` after a signal. A signal during the
backup phase exits `128+N` with the sources unchanged and retains nothing (R1, ruled on
#213); the shell engine reported `3` there. A destination reached through a symlink is
refused.

Shared-file edits are sequential developer operations, not parallel maintenance.

### Codex payload closure

Codex is not just a fourth ARG. An exact tag names a release, not bytes, so
`images/tools/codex/pin.json` commits both maintained Linux payloads with their
exact URLs and SHA-256, the original release metadata, the original
`codex-package_SHA256SUMS` and both original legacy `.sigstore` bundles. Read
[ADR 0009](docs/adr/0009-codex-payload-pins.md) and the
[policy](docs/image-input-policy.md#codex-standalone-payloads) before changing it;
the operational facts are:

```bash
script/dev/pin-codex.sh --check     # offline: evidence hashes, policy, ARG/label
script/dev/pin-codex.sh --version rust-v0.163.0 --cosign /abs/cosign
bash script/build/agent-versions.sh --check # the same check through the bumper
bash script/build/agent-versions.sh --write --cosign /abs/cosign
```

- `cosign` **v2.4.1** is a reviewed maintainer prerequisite, installed by your own
  reviewed host-tool process. It is not an image input, the writer never downloads
  or substitutes it, and it must report `v2.4.1` before any fetch. It needs network
  access to Sigstore's production TUF root; the check fails closed without it.
  `--probe-cosign /abs/cosign` is the offline, read-only form of that check, and the
  bumper runs it before it resolves a single upstream tag.
- Every write mode (`--version`, `--stage-dir`, `--publish-stage`) refuses
  `GITHUB_ACTIONS=true` **before** it does anything; `--check` and `--probe-cosign`
  are read-only and stay available there. `--stage-dir DIR` writes only into a
  directory that is absent or empty, is never reached through a symlink, and is
  owned by you with no group/other access (0700): a staging directory holding
  anything is refused rather than emptied, so a mistaken argument cannot delete
  unrelated files. The check and the writes are the same operation on the same
  inode — the directory is opened `O_DIRECTORY|O_NOFOLLOW` and every file is
  created through that descriptor with `O_CREAT|O_EXCL|O_NOFOLLOW` — so replacing
  the checked directory with a symlink cannot redirect a write, and a swap is
  reported instead of being followed. `--publish-stage` reads the proposal the
  same way, prints the absolute directory it read, and never removes it: the stage
  is the maintainer's, not the publisher's, so on 3 (and after a signalled rollback)
  it is retained and printed beside the publisher's own work directory, and a
  successful publish leaves everything in it — including files it did not put
  there — untouched.
- One write run resolves the exact release, downloads both payloads and both
  bundles, verifies both with the real verifier under the exact workflow identity
  and issuer, preflights both archives, and publishes the pin, its four evidence
  files and `ARG AGENT_VERSION_CODEX` in **one** transaction. A second architecture
  or signature failure publishes nothing.
- The same release is checked, not trusted: a changed payload, checksum manifest or
  metadata security projection is refused with an upstream-rewrite diagnostic and
  is never re-pinned automatically. A metadata download-count-only change is a
  repeat, and the run prints `unchanged` with byte-identical output.
- Rollback: `0` published or unchanged, `1` failed with sources unchanged or fully
  restored, `2` usage, **`3` incomplete rollback**. On 3 the shared publisher's
  retained directory *and* the owner scratch directory are printed absolutely;
  both are preserved and must be recovered before further edits, builds or commits.
  For a standalone `--version` run the owner scratch keeps the staged six-file
  proposal. The publisher disposes of that scratch itself — it removes it on a
  decided outcome and retains and prints it otherwise — and it ends the process,
  so no report of its own outcome can disagree with its exit status. Those paths
  are proved where the transaction is: `internal/publication/windows_test.go`
  re-executes the test binary for each signal window — including the last gap, between
  the decision and the commit — and asserts the real exit status, every destination's
  bytes and mode, the retained backups' bytes and modes, the `.complete` marker, the
  retained `recovery.json` entry by entry with the backup each entry names resolving to
  that destination's committed bytes, and whether the report was printed (at 3 the
  success line may already be on stdout: the status is what says the outcome is not
  known); `publish_test.go` holds the 20-cell inclusive rollback matrix. The seam that
  drives those windows is an unexported function field on the transaction: it is
  compiled into every build, and `go tool objdump` on a built `avm-pin` shows its nil
  guard — it ships and cannot be reached, rather than not shipping at all.
  `go test ./script/test/pinsuite/agentversions` keeps the bumper's side of it — a refused run leaves
  the closure byte- and mode-identical, and the bumper keeps its own scratch at every
  one of the four places the publisher can retain it (agy, claude, the Codex staging
  step and the Codex publication, each with its own case) and deletes it for a decided
  outcome, success or failure.
- Every upstream request is bounded by one 300 s budget for the whole request —
  connection, headers, redirects and body — enforced by an independent timer as
  well as by per-read re-clamping, so a peer that drips bytes cannot hold a
  maintainer run open.
- After a real bump a human must update the Codex default in
  `script/test/fixtures/installer-egress/selections.tsv` and review it. The tool
  deliberately does not edit that file, and there is no alternate Codex selection
  (the column is `-`): an arbitrary exact Codex version is not installable.
- The suite is `go test ./script/test/pinsuite/codex`. Its fixture builders are
  also commands, and both are the builders the cases call:
  `bash script/dev/avm-test.sh write-fixture --tool codex --dir /abs/DIR
  [--version rust-v0.163.0]` writes the committed-shape closure
  `script/test/codex-installer.sh` mounts, and `write-installer-fixture --tool
  codex --dir /abs/DIR --release rust-v0.163.0 --target TRIPLE --native-script
  /abs/FILE [--package-version V] [--package-target TRIPLE]` writes the closure,
  the six upstream documents, the selected `archive.tgz` and the served tree the
  hook, bumper and vendored-installer suites consume. Every path must be absolute
  (the wrapper runs from the checkout) and every triple is validated against the
  two maintained ones.
- Native evidence is mandatory and is not replaced by fixtures:
  `bash script/test/shipped-installer-network.sh agent-vm-base:local --platform linux/<arch> --tool codex`
  plus the full strict run, and the standard-image audits, on native amd64 **and**
  arm64, at the proposed commit.

Local transactional replacement backs up every destination before publishing.
A failed partial copy restores the failing destination too, in reverse order,
including removal of originally absent paths. Status 1 means restored failure;
2 means usage; **3 means incomplete rollback**. On 3, callers preserve the entire
scratch directory and print its absolute recovery path. Stop and recover from
those backups before further edits/builds/commits. Never delete recovery material
as routine cleanup or mistake a failed operation for a successful bump.

### agy hash-only pin

The standard image's seventh agent, Google's Antigravity CLI, has **no upstream
signature, attestation or immutable release**. Read
[ADR 0012](docs/adr/0012-agy-hash-only-artifact-pin.md) and the
[policy](docs/image-input-policy.md#the-agy-hash-only-artifact) before changing
it; it is the weakest trust guarantee in this repository and it is deliberate.

```bash
bash script/dev/pin-agy.sh --check          # offline: evidence hashes, ARG/label, not a fresh corroboration
bash script/dev/pin-agy.sh --version 1.4.11
bash script/build/agent-versions.sh --check   # agy then Codex, through the bumper
bash script/build/agent-versions.sh --write --cosign /abs/cosign
```

- The pin (`images/tools/agy/pin.json`) commits both architectures' URLs and
  SHA-256 **and** SHA-512, plus the release metadata and both updater manifests by
  SHA-256. `images/tools/agy/` is **not** a base input: nothing in
  `images/base-inputs.sha256` covers it.
- Only `avm-pin agy` (through `script/dev/pin-agy.sh`) writes it. It accepts an
  archive only when the
  downloaded bytes equal **both** GitHub's asset digest and Google's manifest
  `sha512`, which is the whole authentication story: one publisher controls both
  channels. Those SHA-256/SHA-512 comparisons are cryptographic *integrity*
  checks; what is missing is publisher *authentication* — no signature,
  attestation or independent identity is verified at build or pin time.
- **Latest-only.** The manifest names one release, so the tool can only pin what it
  currently names: an older `--version` is refused, not fetched, and a
  same-release upstream rewrite is refused, never re-pinned. A repeat run keeps
  the committed evidence bytes, so a download-count change is not a diff.
- The suite is `go test ./script/test/pinsuite/agy`. Its fixture builder is also a
  command, `bash script/dev/avm-test.sh write-fixture --tool agy --dir /abs/DIR
  [--version 1.4.11]`, which publishes one release through the real writer and
  copies the closure out. `--dir` must be absolute: the wrapper runs from the
  checkout. `go test ./script/test/pinsuite/agentversions` feeds the bumper from
  it, so the bytes that suite is driven with are the bytes the agy suite checks.
- Write mode is one transaction through the shared publisher with the same
  statuses: `0` published or unchanged, `1` restored failure, `2` usage, `3`
  incomplete rollback (both directories printed absolutely — stop and recover),
  `128+N` after a signal whose rollback restored the sources (the six
  signal windows and what each retains: the `internal/publication` package
  header). `go test ./script/test/pinsuite/agentversions`
  opens both printed directories and checks all five proposed files, every
  numbered backup's bytes and mode, and the `.complete` marker.
- The bumper publishes agy **before** the Codex transaction, because the manifest
  can move between resolution and pinning and because the Codex publication masks
  the other single-slot ARGs but not `AGENT_VERSION_AGY`.
- After a real bump a human must update the `agy` default in
  `script/test/fixtures/installer-egress/selections.tsv` (the alternate column is
  `-`: an arbitrary exact agy version is not installable). The tool does not edit
  that file.
- Native evidence: `bash script/test/shipped-installer-network.sh agent-vm-base:local
  --platform linux/<arch> --tool agy` plus the standard-image audits on native amd64
  **and** arm64. The build reaches one URL — the pinned release asset — and the
  manifest host, tag API, GCS and `latest` paths are denied.

### Claude native payload pin

The standard image's Claude Code install is a **committed payload closure** whose
native installer runs offline. Read
[ADR 0013](docs/adr/0013-claude-native-payload-pin.md) and the
[policy](docs/image-input-policy.md#claude-native-payload) before changing it.

```bash
script/dev/pin-claude.sh --check      # offline: evidence hashes, signature, signer policy, ARG/label
script/dev/pin-claude.sh --version 2.1.319
bash script/build/agent-versions.sh --check   # agy, Claude, then Codex
bash script/build/agent-versions.sh --write --cosign /abs/cosign
bash script/test/shipped-installer-network.sh agent-vm-base:local --platform linux/<arch> --tool claude
```

- `gpg` (with `gpgconf`) is a maintainer prerequisite, and `/tmp` must be
  writable: every verification uses a private 0700 `GNUPGHOME` under `/tmp`,
  whatever `TMPDIR` is. A deep temp path would otherwise break `gpg-agent`'s
  socket.
- Every **initial** request the writer makes is on `downloads.claude.ai`
  (manifest, signature, published key, both executables). The shared owner
  transport may follow a redirect only to
  `release-assets.githubusercontent.com` or `objects.githubusercontent.com`, and
  a redirect cannot change what is adopted: the manifest and signature only count
  when the committed key verifies them, the published key only when it is
  byte-identical to the committed one, and an executable only when its SHA-256
  and size equal the signed manifest. The build's egress gate denies every
  redirect and learns nothing.
- The release key `images/tools/claude/claude-code-release-key.asc` is committed
  **by hand**. The writer refuses a published key that differs from it, with
  `the published release key changed`.
- A same-release upstream rewrite (manifest, signature or an executable digest)
  is refused, never re-pinned; a repeat run prints `unchanged`.
- Write mode is one transaction through the shared publisher with the usual
  statuses: `0` published or unchanged, `1` restored failure, `2` usage, `3`
  incomplete rollback (both directories printed absolutely — stop and recover),
  `128+N` after a signal whose rollback restored the sources (the six
  signal windows and what each retains: the `internal/publication` package
  header). A successful run prints the
  field-by-field payload delta first.
- After a real bump a human must update the `claude` default in
  `script/test/fixtures/installer-egress/selections.tsv` (the alternate column is
  `-`: an arbitrary exact Claude version is not installable). The tool does not
  edit that file.
- Native evidence: `bash script/test/shipped-installer-network.sh agent-vm-base:local
  --platform linux/<arch> --tool claude` (one `ALLOW` line, plus the
  real-network `DENY` control) and the standard-image audits on native amd64
  **and** arm64.
- The suite is `go test ./script/test/pinsuite/claude`. Its fixture builder is also a
  command, `bash script/dev/avm-test.sh write-fixture --tool claude --dir /abs/DIR
  [--version X.Y.Z] [--signer /abs/DIR]`: a committed-shape closure signed by a
  throwaway key, plus the upstream tree `go test ./script/test/pinsuite/agentversions` serves. The
  same command's `keygen`, `elf` and `closure` verbs build the per-case fixtures the
  hook and vendored-installer suites check. Every path it is given must be absolute:
  the wrapper runs from the checkout, so a relative path would name a different tree
  than it did for the caller, and it is refused rather than guessed.

**Key rotation (manual; not supported by the writer in this release).**

1. When the writer refuses with `the published release key changed`, nothing has
   been written and the committed closure still verifies. Builds are unaffected.
2. Do **not** replace `claude-code-release-key.asc` in place, even together with
   `REVIEWED_SIGNER_FINGERPRINT` and the Rust `CLAUDE_SIGNER`. The committed pin
   records the old key's `sha256` and fingerprint, so its verification — every
   build of that commit, `--check`, and the writer's own committed-state step —
   would refuse, and the writer would stay unusable.
3. Verify the new key out of band (the fingerprint published at
   <https://code.claude.com/docs/en/setup> and any Anthropic announcement) and
   record the evidence in a new issue.
4. Adoption is a separate reviewed change that adds a rotation path: the writer
   verifies the committed closure against the key **it** names, verifies the
   proposal against the new key, and publishes the new key, the pin, both evidence
   files, the ARG and both constants in one transaction whose delta prints both
   fingerprints. Until that exists, a release signed only by a new key cannot be
   adopted.

Vendored updates require upstream snapshot + reviewed patch + byte-equivalence
checks, provenance and license review. Zellij changes require independently
reviewed archive SHA-256 pins for both architectures. Installer defaults also
require reviewed `script/test/fixtures/installer-egress/selections.tsv` updates
and strict restricted-egress tests, never automatic allowlist broadening.

Example images under `examples/layers/` are not part of the standard product and
publish nothing. `contracts.sh` checks them statically, and
`example-layers.yml` builds every one of them cold on amd64 and arm64 when a
change touches that context or a shared build input; an unrelated change starts
no layer build. `script/ci/layer-changes.sh` (the `avm-ci` binary) does the
per-layer narrowing and `script/ci/layer-build.sh` (the `avm-ci layer-build`
binary) does the cold build, including the parent pull and the platform
inspections
([ADR 0010](docs/adr/0010-layer-build-ci.md)).
`chrome-devtools` additionally keeps its runtime suite, and the interrupted-run
path (cleanup after the workflow watchdog fires) is re-proved by
`bash script/test/chrome-example-watchdog.sh` in the arm64 row after the suite,
reusing its inspected parent image ID. Every row also checks the request labels
of its built image against its recipe and its inspected parent in INSPECT, and
the layers with a fixture under `script/test/fixtures/network-requests/`
(`rust-dev`, `go-dev`) run the restricted-egress smoke in an EGRESS phase inside
the same cold build ([ADR 0014](docs/adr/0014-image-network-requests.md)). The
Rust and Go suites stay manual maintenance evidence. Their pin policy and bump
order are in
[Example images](docs/image-source-ownership.md#example-images-exampleslayers).

The Chrome harness reserves 90 seconds total for cleanup (5 seconds per client,
plus escalation and evidence). Any supervising watchdog's TERM grace must exceed
that budget plus a 5-second margin; use `host-watchdog.py --grace-seconds 110`.
Its default 10-second grace can kill cleanup before evidence or removal finishes.
Set `CHROME_EXAMPLE_WATCHDOG_GRACE_SECONDS=110` alongside that flag to enable the
harness's fail-fast contract check; it cannot discover arbitrary parent settings.
The interrupted-run control uses the same grace. Its slow-cleanup case simulates
a daemon outage with a reduced, scratch-only 9-second cleanup budget: a listing
must time out, the next must be `skipped-deadline`, and cleanup must report failure.
Ordinary listings and real suite runs must instead complete cleanup successfully.

## Chrome example MCP maintenance

The Chrome example installs one pinned `chrome-devtools-mcp` selection. Only
`script/dev/upgrade-chrome-devtools-mcp.sh` writes the committed inputs; a build
only verifies them. Run it on a maintainer host, never in CI (it refuses
`GITHUB_ACTIONS=true`):

```bash
bash script/dev/upgrade-chrome-devtools-mcp.sh [VERSION]
```

`VERSION` defaults to the registry's `latest`, which discovery only proposes: the
resolve step still applies the pinned age and trust policy. The script
re-resolves the lock inside the parent image, pins the bytes, requires the
published tarball's SHA-512 to equal the lock integrity, verifies the npm SLSA
provenance under the identity in `script/build/chrome-mcp-provenance.sh`
(repository `ChromeDevTools/chrome-devtools-mcp`, its publish workflow, OIDC
issuer `https://token.actions.githubusercontent.com`, source ref
`refs/tags/chrome-devtools-mcp-vX.Y.Z`, `--deny-self-hosted-runners`, empty
`GH_CONFIG_DIR`, no token), and publishes the four inputs plus the bundle as one
transaction. Missing or unverifiable provenance is a hard failure; do not add a
hash-only exception.

Prerequisites: Docker with a running daemon, `jq`, `gh` (tested 2.97.0; needs no
login or token), `curl`, GNU coreutils (`timeout` must be GNU; `sha256sum`,
`sha512sum`, `base64`, `od`, `awk` and `cmp` are also called), and network
access. The first adoption, with no lock, pins or bundle committed, skips the
committed-input check; every later run requires the committed inputs to pass
`check` first, and any other mix of missing files is refused as partial pinned
state.

Status 0 means published or unchanged (a repeat run prints `unchanged`); 1 means
failed with the sources unchanged or fully restored; 2 is usage; 3 means the
publication result is undecided or a rollback is incomplete — the scratch
directory is retained and its path printed, and must be recovered from before
further edits, builds or commits; a signal reports 128+N, or 3 when its window
cannot restore the sources. The same statuses hold for `upgrade-dsh.sh`, whose
signal window starts before the first child: a TERM while a child is running records the
signal in the publication so no commit can win, ends every child's process group, removes the invocation scratch (and the publication's work directory) and exits
143 with the sources untouched. The group gets an eight-second grace before KILL, which
outlasts the composed helper's own six-second escalation; a group the helper created for
its manager is ended by that helper within that window rather than by the outer
lifecycle, which never tracked it. Never hand-edit a pin to clear a failure.

agent-vm launches `npx -y chrome-devtools-mcp@1.0.1` and the wrapper maps exactly
that spelling. Publishing a different version makes the launcher's MCP entry
refuse with exit status 2 until agent-vm changes its argv, so coordinate such a
bump before merging; the updater warns for that case. The pinned policy and
wrapper behaviour are documented in
[Example images](docs/image-source-ownership.md#chrome-mcp-pin) and
[the Chrome example README](examples/layers/README.md#pinned-mcp-package).

`bash script/test/chrome-example.sh` re-verifies the committed bundle under the
same identity, so it requires `gh` too.

## dsh maintenance and graph freeze

dsh uses four reviewed pnpm inputs (`package.json`, `pnpm-lock.yaml`,
`pnpm-workspace.yaml`, `pnpm-inputs.sha256`) and the inherited base manager.
`--pnpm` and `AGENT_VERSION_PNPM` accept only empty or the base pin;
`packageManager` is an assertion, not another selection, and its owner is the dsh
project reader the composed helper runs (`pnpm-lock check`, and `dsh-prepare-lock` for the
image path); the developer upgrade does not restate it. `upgrade-dsh.sh` keeps its
path and usage and is a locator: it resolves the directory it stands in and `exec`s
`avm-pin dsh-upgrade --project DIR …`, where the policy lives
(`internal/dshwriter`, #263). The script's refusals, the cordis step, the focused gate
and the publication are the verb's; the recipe-contract staging verbs, the manager under
`run-pnpm.sh`, the focused harness, `prepare-lock.sh`, npm, `git ls-files` and the two
shared shell helpers stay children. Host image maintenance
requires authenticated pnpm **11.11.0**, never a PATH `pnpm` 12, and Go: a host
upgrade builds and authorizes the native composed helper
(`script/build/recipe-contract.sh --native`) before the first graph check, so a
source checkout on its own is not a runnable contract directory. Empty/equal
preparation checks all four file bytes and the graph without starting a package
manager. A changed exact dsh selection re-resolves from the manifest and the
reviewed workspace: it freezes retained identities, may replace transitives within
dsh's own closure, and is not fully transitive-frozen. Read
[ADR 0003](docs/adr/0003-dsh-graph-freeze.md) and the
[migration ledger](docs/standard-pnpm-migration.md).

A refresh (`prepare-lock.sh --refresh-lock`, and every `upgrade-dsh.sh` run)
resolves without the committed lock as a seed, so a retained package whose
upstream metadata moved (a new `deprecated` notice) can leave only through a
resolution that drops it. Every changed selection resolves the same way and is
compared the same way, so the image build, the CI changed leg and a developer
upgrade obey one rule; `--refresh-lock` asks for the same resolution when the
selection did not change. See
[ADR 0003 § Amended by #134](docs/adr/0003-dsh-graph-freeze.md#amended-by-134-what-a-refresh-re-resolves-2026-11-01).

Cordis overrides are derived without the old map before any final resolution. A
changed map stops an ordinary upgrade. They are also what keeps the exact-peer
oracle meaningful when upstream stops declaring the Cordis family exactly: each
reviewed selector must be honoured by the resolved graph — one instance, at the
pinned version — and only then is that family counted as exact. A family the graph
resolves elsewhere, twice, or not at all is refused. Use
`bash images/tools/dsh/upgrade-dsh.sh VERSION --propose-cordis-overrides /tmp/dsh-cordis.json`,
review the exact requirements/delta, then
`bash images/tools/dsh/upgrade-dsh.sh VERSION --cordis-overrides /tmp/dsh-cordis.json`.
The supplied map must match independent derivation; real native install/web/
subprocess gates run before publication. A failed compatible changed-selection
leg remains blocked, not a synthetic success. The four inputs and central
Dockerfile publish transactionally; rollback status 3 retains recovery material
and requires recovery before further work, and the retained path the developer
upgrade prints is the directory it leaves behind: the upgrade's own scratch,
holding the staged inputs under `final/`.

Lock work on a host without the Linux launcher (macOS) authenticates the stock
distribution instead of using PATH pnpm: the host manager
(`images/tools/pnpm-host-manager.py`) authorizes the consumer's capability, then
asks the composed helper — `recipe-contract pnpm-extract` — to fetch the reviewed
pin's own URL through `internal/fetch`, authenticate the bytes, validate the
member inventory and unpack the package into invocation-owned scratch, and hands
back argv for that `package/bin/pnpm.mjs` with an absolute Node path, the five
defaults and a private HOME/XDG. Node is a prerequisite, and it is run by absolute
path; nothing here is a launcher claim. The pin, digest, member and package rules
exist once, in `internal/pnpm`, so a host cannot execute a distribution the image
would refuse. The upgrade script does this internally; run it, do not reconstruct
the argv by hand. The five image defaults arrive
through the exported environment plus the explicit policy flags on every manager
call, and the resolving call is `install --lockfile-only --no-frozen-lockfile`,
which re-verifies the emitted lock.

```bash
go test ./script/test/pinsuite/dshpreparelock/...  # preparation and owning install, rows + fixture
go test ./script/test/pinsuite/dshverify          # the installed-payload gate
go test ./script/test/pinsuite/dshupgrade/...      # the dsh upgrade workflow, rows + fixture
python3 script/test/dsh-project.py
go test ./script/test/pinsuite/upgradescripts
python3 script/test/standard-node-layout.py --self-test
bash script/test/standard-node-policy.sh --self-test
bash script/test/standard-node-consumers.sh --self-test
node script/test/pnpm-lock-inputs.mjs
```

Focused real runs need a native base image and take the dsh handler, the changed
`0.1.5-rc.1` candidate and the policy matrix separately. A stale local base makes
them diagnostic; only clean native amd64 **and** arm64 runs at the proposed SHA
are acceptance:

```bash
bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer dsh --platform linux/arm64
bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer dsh --version 0.1.5-rc.1 --platform linux/arm64
bash script/test/standard-node-policy.sh agent-vm-base:local --consumer dsh --platform linux/arm64
```

## Release verification pinsuite

`go test ./script/test/pinsuite/release` runs the release interface, preflight and
subprocess controls as a serial black-box pinsuite. A filtered run is not a gate:
set `AGENT_VM_RELEASE_ALLOW_PARTIAL_RUN=1` only when running a selected subset
locally (for example, one named control during diagnosis).

## Contributor prerequisites and fast gates

Build users need Docker and Go: `images/build.sh` compiles the `recipe-contract`
helper on the host (GOTOOLCHAIN=auto may download the version go.mod selects) and
passes it to the build as a named context. Contributors running contracts need
Bash, git >= 2.30, jq,
Node/npm, Python 3, GNU coreutils (`timeout`, `stat -c` for the roc-dev verifier
controls, and `sha256sum` for the committed base-input manifest), `xz` on Linux
(GNU `tar -cJf` in the shellcheck suite's fixture), **ShellCheck 0.11.0**,
**actionlint v1.7.7**, and
Rust/rustfmt/clippy **1.100.1** for the independent test-only Cargo package.
The fixture tests trace `commit`'s maintenance child, which git 2.30 introduced.
`#!/bin/sh` scripts are syntax-checked with `dash -n` (macOS ships `/bin/dash`);
without dash the gate falls back to `sh -n` with a note, and CI requires dash.
The example-layer harness suite is `script/test/pinsuite/layerbuild` (over
`pinsuite/harness`, plus `internal/layerbuild`'s bounds, evidence and JSON unit
tests). Its baseline prerequisites are `bash`, `python3`, `git`, `go` and `tee`;
GNU `sha256sum`, GNU `stat -c` and GNU `timeout` are checked only by the
installer and Roc tests that need them, so a host without GNU coreutils still
runs the runner lifecycle cases and fails only those tests.
The Rust fixture suites (`script/test/rust-toolchain-pins.py`, still Python, and
`go test ./script/test/pinsuite/rustmaintenance`) need a real `gpg` and `go`: both
drive the layer's helper and the `avm-pin` writer
as child processes over a signed synthetic distribution, and the maintenance suite
builds the writer itself with `-tags example_fixture` -- the only way the fixture
byte store reaches it, and not something a maintainer run or an image build can
pass. They run no Python under test and install no audit hook: the programs under
test are Go and shell. Since #245 they no longer compare two implementations
either; each suite's header states which claims it froze and what a drift can no
longer be caught by. #254 did the same for the gopls closure suites, which drove the
last two Python programs under test. gpg-agent's socket path is a unix socket of at most 104 bytes
on macOS, so each row gets a short `TMPDIR` of its own; a deep temp path fails with
`can't connect to the gpg-agent: File name too long`.

The OS boundary in `script/test/fixtures/rust-toolchain/sandbox.py` -- network
isolation, a filesystem view and, on macOS, an executable allowlist -- is used by
the **gopls closure** suites, which run the real `go` inside it: a native child is
not covered by any Python control in the parent, which is why the boundary is the
operating system's. Off-host traffic is
denied and only loopback is usable on both platforms. Executable allowlisting is
macOS-only: `sandbox-exec` checks every `exec` against the declared paths, so a
copy of an allowed binary does not start. Linux needs `bubblewrap`
(`apt-get install bubblewrap`) and a kernel with Landlock
(`CONFIG_SECURITY_LANDLOCK`, 5.13+). Ubuntu 24.04 also restricts unprivileged
user namespaces; on a disposable runner that needs
`sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0` (the contracts
job sets it) or bubblewrap cannot configure its network namespace. The network
namespace and the filesystem view are the OS layer's guarantee, and Landlock's
`EXECUTE` rules refuse a *direct* `exec` outside the list -- but a listed ELF
loader can start another program without a kernel `exec` of that file, so this is
not an executable allowlist. On Linux the authority for which programs run is the
reviewed executable list plus review — #254 retired the in-process Python audit hook,
because no Python program under test runs in a fixture child any more and a hook with
no subject is not evidence. The kernel-side loader gap is follow-up work (#114), not a
property the suites claim. On a host with neither sandbox tool, the gopls suites exit
nonzero before running anything under test.

The dsh upgrade suite's refused runs need the same kind of prerequisite, and it is
not optional: `script/test/pinsuite/harness/confine.go` runs those rows under an OS
exec boundary so that "the refused run started no child" is a claim about the exec
and not only about the names the fixture answers. macOS uses `sandbox-exec` with an
exec allowlist by EvalSymlinks-resolved path, so an absolute-path child and a linked
host tool are both refused. Linux uses `bubblewrap` with an empty root -- the same
`apt-get install bubblewrap` and Ubuntu 24.04 sysctl as above -- and, as with the
gopls suites, that is a filesystem view rather than an allowlist. A host missing the
tool fails the suite before any case runs; there is no unconfined fallback. The
probe in that file also proves the mutant it prevents is live, so a launcher that
cannot start anything is not mistaken for a boundary.
On macOS:

```bash
brew install coreutils jq shellcheck actionlint
export PATH="$(brew --prefix coreutils)/libexec/gnubin:$PATH"
# If Homebrew shellcheck is not 0.11.0, install the reviewed release (any absolute dir outside the checkout):
bash script/dev/install-shellcheck.sh "$HOME/.local/opt/shellcheck-0.11.0"
export PATH="$HOME/.local/opt/shellcheck-0.11.0:$PATH"
# If Homebrew actionlint differs, install the reviewed version (Go required):
go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.7
export PATH="$HOME/go/bin:$PATH"
rustup toolchain install 1.100.1 --component rustfmt --component clippy
bash script/test/contracts.sh
go test ./script/test/pinsuite/agentversions
go test ./script/test/pinsuite/upgradescripts
```

`contracts.sh [--guard-only]` works from any cwd; both modes first run
`bash script/build/base-inputs.sh --check`, so a stale manifest or extension
default fails before any suite. Default runs the explicitly
listed hermetic suites, watchdog, transactional/gate/helper controls, the
dsh project authorization/publisher unit table, the independent layout oracle
`--self-test`, the policy harness `--self-test`, the finished-image oracle
`--self-test`, and `example-layers.sh --self-test`; both
modes run syntax checks by shebang (dash for sh scripts when available),
pinned warning-level shellcheck, Python AST, Node syntax, Rust
test/fmt/clippy and pinned workflow lint, plus the example-image contract
(`example-layers.sh`: Chrome capability/wrapper recipe text, parent/digest ARG
shapes and checksum tokens, default-severity shellcheck of the listed example scripts).
Do not discover and execute every `.sh`: installers are not host test entrypoints.
Contributor tooling lives in `script/dev/` and is never a suite.
Inline Node programs in the agent wrappers carry their own
`# shellcheck disable=SC2016` directives; warning-level lint does not rewrite
reviewed runtime bytes to silence them. `script/test/claude-wrapper.sh` covers
the Claude wrapper contract alongside `pi-wrapper.sh`.

```bash
(cd script/test/image-sources && cargo test --locked)
(cd script/test/image-sources && cargo fmt --check)
(cd script/test/image-sources && cargo clippy --locked --all-targets -- -D warnings)
actionlint .github/workflows/*.yml
bash script/test/standard-image.sh --self-test
go test ./script/test/pinsuite/baseinputs
bash script/build/base-inputs.sh --check
```

Rust guards retain lock/parser mutation checks and narrow source-presence checks;
static strings do not certify actual installation. The real final-certification
suite tests strict nine-record bytes and a genuine fixed-path Codex verifier
with a wrong-version PATH shadow that the final gate must reject.

## Expensive acceptance and CI

Inspect the context's daemon-backed `docker` driver and actual daemon storage.
Full standard requires at least **25 GiB free after base**, ideally 35–40 GiB.
Do not attempt it below threshold. No reduced image, skipped agent or emulation
substitutes for full native amd64 and arm64 evidence.

A `docker run -v` source is resolved in the daemon's filesystem, not the
caller's. A colima daemon does not share the host's `/tmp`, so a suite that
mounts a `mktemp -d` directory from the default `$TMPDIR` mounts an empty one:
`pi-runtime.sh` reports that as `FAIL: codex <fixture>: fixture changed`, a
fixture error for a host mount. Point `TMPDIR` at a directory the daemon shares:

```bash
mkdir -p "$HOME/tmp"
TMPDIR="$HOME/tmp" bash script/test/pi-runtime.sh agent-vm-base:local agent-vm-standard:local
```

Suites that keep scratch under the checkout (`target/`) are affected only if the
checkout itself is under a path the daemon cannot see.

`standard-image.sh BASE STANDARD [--platform linux/ARCH] [--expect suffix=version …]`
audits finished images, not builds. Expectations derive from committed sources,
not labels. Exact overrides require independent `--expect`; labels and reports
must agree. It checks nine records, exact wire reports, four numeric UID/GID
pairs, Pi warning/provider registration, committed unchanged locks, agent
wrapper seeding (synthetic plugin and bridge fixtures via `wrapper-seeding.sh`)
and disposable T5 negatives. Seeding lives in the `pi` and `claude` agent
wrappers, so it runs when an agent runs, never from Docker CMD.
`pi-runtime.sh BASE STANDARD` retains deeper credential-free runtime behavior,
replacement, warning, bridge and wrapper seeding cases. Container checks do not
prove VM provisioning, authenticated sessions or actual LSP execution.

`standard-image.sh --pi-audit-status BASE_IMAGE [--platform linux/ARCH]` runs the
real generated Pi access audit against a controlled fixture (no full standard).
It requires a nonzero verdict when the Pi command (PATH wrapper) fails even if
the later extension-content check passes, and when the content check fails
independently. When both fail, both reasons are reported: a later passing
check must not overwrite an earlier failure. CI runs it in the native audit
phase.

```bash
bash script/test/shipped-installer-network.sh agent-vm-base:local --platform linux/arm64
# Runtime network requests: the built layer's own label, a strict proxy and a
# denial control. Opt-in per layer, through its fixture directory; the evidence
# (summary.txt, egress-strict.log, egress-destinations.log) lands in the given
# directory.
bash script/test/network-requests-egress.sh --image agent-vm-rust-dev:dev \
  --layer rust-dev --platform linux/arm64 --evidence-dir target/ci-logs/egress-rust
# Repository base identity: base stamp == this checkout, stale/stamp-less bases
# refused by both consumers, and the same identity under both helper deliveries.
bash script/test/parent-identity.sh agent-vm-base:local --platform linux/arm64
# Strict defaults: all three vendored installers, the separate pnpm plugin profile and denied-latest control.
# --overrides adds tracked exact alternates; --observe is NEVER acceptance.
# Redacted request evidence (one log per selection plus the mutation) is written
# under target/ci-logs/installer-egress-<run>/ and uploaded; a run that writes no
# evidence fails, and mitmdump runs as the invoking numeric uid with --cap-drop
# ALL so it can write its invocation-owned cert/log mounts.
```

CI uses read-only permissions, pinned actions and checkout without persisted
credentials. `example-layers.yml` has provisional bounds. Its `changes` job is
5 minutes checkout + 10 selector + 5 summary + 10 upload inside a 35-minute job.
Each native row is 5 checkout + 10 setup-go + 10 toolchain assertion + 10 build
avm-ci + 20 prerequisites + 80 cold build (the runner's own 4500-second
supervisor plus 90-second TERM grace) + 5 summary + 10 upload = 150 inside 160; a
row whose layer has an egress fixture spends 5 + 10 + 10 + 10 + 20 + 105 (the
runner's 5700-second supervisor plus 290-second grace, because it must outlast
both escalation windows of the smoke's own watchdog, of which the EGRESS phase is
940 seconds plus two 100-second windows) + 5 + 10 = 175 inside 185. A Chrome row
adds its 60-minute suite
(3300-second watchdog plus
110-second grace, 3520 < 3600) and the 14-minute arm64 watchdog control
(600-second watchdog plus 110-second grace, 820 < 840), 224 inside 235 (249
inside 260 if a runtime-suite layer gains a fixture). The selector picks both the
row and the cold-build ceilings from fixture discovery, never from a list of
layer names. Reset
bounds to at least 1.5× the first green per-layer, per-architecture measurements,
keeping these floors. `contracts.yml` is PR/push/manual and reusable via `workflow_call`;
expensive build/audit workflows invoke it as a local prerequisite job (`needs`).
`build-local.yml` builds/audits one full product on native `ubuntu-24.04` amd64
and `ubuntu-24.04-arm`. Every bounded step plus the evidence upload fits the job:
20 minutes prerequisites + 20 minutes capacity/builder + 180 minutes build +
120 minutes audit + 10 minutes upload = 350 minutes inside a 360-minute job, and
each host watchdog is shorter than its own step bound so a step timeout cannot
pre-empt the audit's measured budget. `installer-network.yml` runs strict default PR audits on
both native architectures, with separate 60-minute base / 90-minute audit bounds
and 180-minute job limits. Optional alternates are manual only. macOS CI is
explicitly deferred; Bash 3.2 checks are local. `release-transports.yml` runs
read-only loopback registry/archive/negative fixture controls, with no GHCR
credentials and no VM boot, on both native architectures; it proves transport
mechanics only, never released-standard acceptance. `verify-release-boot.yml`
boot-verifies a published release on hosted amd64 after publication, on dispatch,
or on `test/release-boot/<VERSION>` pushes; never a PR gate. Arm64 boot stays native.

Hosted runner cleanup names four unused SDK directories only, is bounded to ten
minutes, and remeasures the daemon filesystem. Capacity/native availability
failure is failure, not green acceptance. Fix/rerun failed mandatory jobs. If a
runner cannot supply evidence, attach equivalent clean native-host runs at the
proposed SHA before merge; postmerge dispatch is not a substitute. Record first
run phase durations per architecture, use at least 1.5× measured maxima and keep
initial floors; if adequate headroom exceeds hosted limits, use recorded native
runs rather than drop audits. Cross-job image transport for a release is limited
to the run/attempt-scoped staging artifact; ordinary PR CI moves no image
archives.

## Standard image publication

`images/standard/version` is the single owner of the image version; bumping it
is a reviewed source change and never bumps any launcher workspace version.
Publication is maintainer-only and manual: `.github/workflows/release-standard.yml`
is `workflow_dispatch` only (no PR/push/schedule trigger and no arbitrary
build-arg/source input), requires `refs/heads/main` of `gregwebs/agent-vm-images`,
and runs in the protected `image-release` environment. Read
[standard image releases](docs/standard-image-releases.md) before dispatching.

Release prerequisites are deployment prerequisites, not PR gates: an
authoritative owner `read:packages` inventory token, the confirmed effective
`Contents: write` grant, GHCR package write and public visibility, and a native
arm64 host with a compatible standalone `msb` runtime (the amd64 boot runs on
hosted CI with the pinned runtime).
Checksum-pinned tooling (Syft `v1.20.0`, gh `v2.97.0`) and apt-selected
skopeo/coreutils/jq/Python (floating OS inputs, versions recorded) are installed only on disposable Linux CI by `script/release/install-ci-tools.sh`;
host operators may provide their own tools but must record exact versions.
Signing and SBOM use GitHub/Sigstore attestations; no custom signer exists.

Merging the release workflow is not release acceptance. #264 remains complete
only after the published prerelease is consumed anonymously by digest and by
exact archive/SBOM on **both** native architectures, both `msb` boots pass, and
a named maintainer reviews the hash-bound evidence and explicitly promotes the
same bytes. A merged workflow or a passing fixture must never be reported as a
native or published acceptance.

### Evidence and failures

Record source/image-repo SHAs, native architecture, driver, daemon free bytes,
commands/statuses, durations, image IDs/sizes, expected selections, tested numeric
IDs and logs/run links. CI always uploads logs and phase measurements, not image
archives. State each not-run check explicitly. Separate fast controls, actual
full installation, optional plugins, strict egress and runtime observations.
A timeout/nonzero is failure. Until both native full builds and mandatory audits
pass, merge remains blocked, even if contracts pass. Publication is
[#264](https://github.com/gregwebs/agent-vm/issues/264) and is described in
[standard image releases](docs/standard-image-releases.md); launcher/submodule
integration is [#265](https://github.com/gregwebs/agent-vm/issues/265).

## OpenCode plugin maintenance

The [OpenCode integration](images/tools/opencode/README.md#image-owned-claude-plugin)
is a new pnpm consumer, not a migration of dsh, Pi, bridge or Copilot (#42 remains
open). Host lock maintenance requires actual pnpm **11.11.0**; pnpm 12 must not
regenerate the lock. Empty/equal preparation validates committed YAML without a
manager or registry call; frozen installation still verifies registry metadata.
The hard-only runner never emits a transport receipt or retries with npm.
The image holds OpenCode at v2.1.4 and the plugin at 1.4.1: every plugin release
from 1.4.2 is upstream-deprecated and OpenCode 2.2.0+ no longer loads it
(images/tools/opencode/README.md). `agent-versions.sh` and the plugin bumper still
resolve a newer floating release, which the standard build then refuses; that is
the migration stop, not something a cooldown can select safely.

Ten required agent records and eight agent verifiers exclude the separate
base-pnpm identity/verification calls. Eleven selection labels include base pnpm;
the plugin manifest's packageManager field creates no additional selection.
The five strict-egress profiles retain the native installers' narrower contracts;
the plugin profile permits only eleven exact package documents and three exact
tarballs, with HTTPS/443/GET/no query and no redirect learning. Both native full
builds, the real launcher policy controls and all runtime/egress audits remain
merge prerequisites. Do not substitute hermetic fake-manager controls for them.


## Go programs

Read [ADR 0017](docs/adr/0017-go-programs.md) for the rule (programs are Go,
shell is for entry points and automation) and [ADR 0004](docs/adr/0004-go-build-helpers.md)
for what the build helpers are and why they exist.
Install the module-owned lint pin through Go's checksum database:

```sh
bash script/dev/install-golangci-lint.sh
GOTOOLCHAIN=auto go test ./internal/... ./images/...
GOTOOLCHAIN=auto go vet ./internal/... ./images/...
golangci-lint run ./internal/... ./images/...
bash script/test/contracts.sh
bash script/test/contracts.sh --guard-only
```

The module is rooted at the repository, which also holds ignored build scratch
(`target/`) and, from #187, self-contained example modules. `./...` would walk
those, so name the package roots: `./internal/... ./images/...`.

Dependencies are vendored (`vendor/`, `-mod=vendor` in every build). To update
one, follow ADR 0001 § Amended by #75. `go mod tidy` and `go mod vendor` are
module-wide: they read every package under the module root, including whatever
stand-alone Go files ignored scratch (`target/`) happens to hold, so run the
update in a checkout without it and bring the result back:

```sh
git worktree add --detach ../avm-go-deps HEAD
cd ../avm-go-deps
GOTOOLCHAIN=auto GOFLAGS=-mod=mod go get go.yaml.in/yaml/v3@vX
GOTOOLCHAIN=auto GOFLAGS=-mod=mod go mod tidy
GOTOOLCHAIN=auto GOFLAGS=-mod=mod go mod vendor
cd - && rm -rf vendor && cp -R ../avm-go-deps/vendor . && cp ../avm-go-deps/go.{mod,sum} .
git worktree remove ../avm-go-deps
```

then review the vendor diff, license/NOTICE and advisories (`govulncheck`), update
the pinned expectations in `script/test/image-sources/tests/image_sources.rs`
(`go.mod`, `go.sum`, `modules.txt`, the file set) and `script/test/recipe-contract-vendor.sh` (`expected_sum`),
run the parity vectors and
`bash script/test/recipe-contract-vendor.sh`, and update the ADR pin row. Never
hand-edit a vendored file.

Build and audit commands (mount `<context>/out`, never a Darwin binary in Linux):

```sh
bash script/build/recipe-contract.sh --native
bash script/build/recipe-contract.sh --platform linux/arm64
bash images/build.sh base
bash images/build.sh standard
bash script/test/tool-access.sh
```

The composed directory is published by two renames, so a reader that resolves it in that
window sees it absent. Anything that keeps running the helper adds `--copy-to DIR`: the
private copy is taken under the publication lock, so a concurrent build — another suite, an
image build — cannot move the binary out from under a reader. The pin suites pass it.

The committed process goldens run in the module tests. For a compatibility
change, run them on Linux as an unprivileged uid and record exact commands,
statuses and any discrepancy under the ADR's evidence policy. The spike's
temporary differential experiment is historical evidence, not a contributor
prerequisite or a maintained test command.

## Bounded pnpm primitives

The default contracts gate replays the parser corpus with the retired JS oracle
at git commit `3b21103` (test-only, no npm/network). Fetch full history before
running it in a shallow clone (`git fetch --unshallow`); CI jobs running
`script/test/contracts.sh` must use `fetch-depth: 0`.

The graph, environment and dsh staging helpers are `recipe-contract`
subcommands ([Go programs](#go-programs)); dsh is built on them
([dsh maintenance](#dsh-maintenance-and-graph-freeze)). Read
[ownership](docs/image-source-ownership.md#bounded-pnpm-primitives-42-pr-1) and the
[parser ADR](docs/adr/0001-build-only-pnpm-graph-parser.md). Go builds the helper;
no host YAML install or package-manager invocation is needed:

```sh
C="$(bash script/build/recipe-contract.sh --native)/out"
"$C/recipe-contract" pnpm-lock check dsh script/test/fixtures/pnpm-lock/tiny-dsh
"$C/recipe-contract" pnpm-lock graph bridge script/test/fixtures/pnpm-lock/real-bridge
node script/test/pnpm-lock-inputs.mjs
bash script/test/recipe-contract-vendor.sh
bash script/test/tool-access.sh
bash script/test/standard-node-consumers.sh --self-test
bash script/test/standard-node-consumers.sh agent-vm-base:local --consumer primitives --platform linux/arm64
```

`pin KIND PREFIX` deliberately rewrites only three-input SHA-256 consistency
pins after full structural/policy validation; builds must never re-pin failures.
Fixtures retain independent expected graphs and a real pnpm 11.11.0 emitted v9
lock. Never use host pnpm 12 for any lock work. The vendored dependency policy
and drift gate are defined in [ADR 0001](docs/adr/0001-build-only-pnpm-graph-parser.md).
Rust inventory guards run without Node, while the dsh graph guards run
`recipe-contract pnpm-lock` as a syntax adapter. `contracts.sh` explicitly runs the
vendor, parser and harness self-tests without Docker. The vendor drift gate
requires the Go proxy and checksum database (and may download the selected Go
toolchain); it is not network-free.

`recipe-contract tool-access [--content | --tree] TARGET...` accepts explicit tree
directories (bare names beneath cwd, not PATH). It audits every physical entry
and symlink hop, rejects external targets/ACLs/special files and preserves lexical
ancestry. Tree readability does not prove bins executable: run normal command/
interpreter/native audits too. OpenCode's independent payload oracle stays intact.

The focused smoke needs an existing native Linux base and daemon-backed Docker
builder (a Darwin client is supported), Python, Node22/pnpm in base and functional
setpriv/Linux access xattrs/MKNOD. No apt/acl/setfacl prerequisite or base rebuild.
It requires 768 MiB free on daemon writable-layer and owned fixture-volume
filesystems: 512 MiB retained reserve plus a maximum 256 MiB setup allocation.
This threshold is **not** the full product's 25 GiB floor. Setup grants MKNOD only
to its own short-lived container; final four UID/GID probes have zero capabilities
and no attached networks. HOME overmounts are declared at create. ACL/device
creation/readback/removal and repaired positives are mandatory, never skips.
Owned logs/provenance are retained in `target/ci-logs/pnpm-primitives-*/`.
The overall watchdog is 1800s, individual runtime probes at most 180s.

`--consumer primitives` and `--consumer dsh` exist in this slice; pi/copilot
return usage2 (dsh accepts `--version EXACT` for the reviewed changed candidate).
The native audit phase runs both focused dsh legs and the policy matrix, records
every leg in `target/ci-logs/durations.txt` and fails if the measured phase
exceeds its predeclared budget (1.5× headroom under the 120-minute step
watchdog) instead of quietly consuming the watchdog.
A local base with matching pnpm bytes but no whole-source provenance provides
diagnostic smoke only. Both clean native CI rows must still build/audit the full
unchanged standard product at the proposed SHA, including current strict egress.
Do not attempt a full local build below the product capacity floor or prune
images to make room. The [failure ADR](docs/adr/0002-pnpm-terminal-failure-boundary.md)
records the proposed later bridge narrowing; no production receipt changes here.
