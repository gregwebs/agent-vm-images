# 0017: Programs are Go; shell is for entry points and automation

Status: accepted. Amends [ADR 0004](0004-go-build-helpers.md) (layout, delivery,
parity bar). Being implemented.

## Context

ADR 0004 and its #75 amendment moved the recipe-contract build helpers to Go.
About 6.4k lines of Python still run as build helpers (pin verifiers, the pnpm
project module, the Pi helpers, the OpenCode probe). Another 3.5k run
in the example layers, 7.5k are maintainer programs (pin writers among them,
some importing build helper modules), 4k are release and CI code, and 75k make
up the test harness. Much of the shell does parsing and policy as well as
orchestration.

## Decision

**Every program in the repository is Go.** That covers build helpers, pin
writers, release, CI and the test harness. Two kinds of code stay as they are:

- **Shell** is for entry points and automation: running commands in sequence,
  passing arguments and handling exit statuses. Simple transforms of data from
  external systems are fine (a jq filter, `awk '{print $2}'`, a sed
  substitution). Parsing documents, policy decisions, loops over records and
  helper functions beyond `fail`/`usage` belong in Go. The `install-*.sh` and
  `verify-*.sh` recipe entry points remain thin shell, so the recipe contract
  is unchanged.
- **Node runtime probes** (`check-runtime.mjs`, `check-claude-runtime.mjs`)
  stay Node because they exist to exercise Node. The other `.mjs` files are
  ported after the Python.

**Layout.** One module rooted at the repository
(`github.com/gregwebs/agent-vm-images`) owns `go.mod`, `go.sum`, the vendored
closure and the Go version. Shared code lives under `./internal`. Each `main`
package lives beside what uses it: `images/recipe-contract` keeps the build
helper subcommands, and the host has one binary per audience (`avm-pin` for
pin writers, plus `avm-release`, `avm-ci` and `avm-test`). Maintainers and CI
invoke host binaries through `.sh` wrappers at stable paths that run
`go run`. The `images/recipe-contract` module is merged into the root module.

**Delivery to product images is the host cross-compile only.** The
`golang:` builder stage that ADR 0004 put in both product Dockerfiles is
removed. `images/build.sh`, CI and the release build always run
`script/build/recipe-contract.sh` (`CGO_ENABLED=0`, `-trimpath
-buildvcs=false`) and pass the result as `--build-context
recipe-contract-bin=…`. `images/` stays the Docker context. Each Dockerfile
keeps a placeholder `FROM scratch AS recipe-contract-bin` stage. Without it,
an unsupplied `--mount=from=recipe-contract-bin` would resolve to the registry
image `docker.io/library/recipe-contract-bin`. The first consuming `RUN` fails
with a message naming `images/build.sh`.

**Example layers stay self-contained.** Users build them with
`agent-vm image build examples/layers/X`, and agent-vm has no
`--build-context` flag. So each example's helper is its own Go module in its
directory, built by the example's own pinned `golang:` stage. The stage is the
recipe's first `FROM`, compiles with `--network=none`, `GOFLAGS=-mod=vendor` and
`GOTOOLCHAIN=local`, and its binary is mounted read-only into the consuming
`RUN`s rather than copied. The committed vendor tree is the build's dependency
closure; `-mod=vendor` is policy, because Go selects vendor mode by default when
`vendor/modules.txt` exists. What authenticates those bytes is the module's own
regeneration-and-diff gate, `script/test/example-helper-vendor.sh`, which runs in
the default contracts mode and not in `--guard-only`. Deleting `vendor/` is a
missing-closure witness, not a proof of vendoring. A guard ties that image to the root `go.mod`
toolchain, in five links. It binds a compiler version and the recipe/inventory
relationship — **not source bytes**: a comment-only edit under `helper/` changes
nothing any gate sees, and binding source bytes for a product image is
[#233](https://github.com/gregwebs/agent-vm-images/issues/233)'s separate question.

1. the stage's own `RUN`: the image compiler must be the helper `go.mod`'s
   `toolchain` line, or the build fails;
2. `script/test/example-layers.sh`: the helper `go.mod`'s `go` and `toolchain`
   lines must equal the root `go.mod`'s;
3. `script/test/example-layers.sh`: the builder `FROM` must be exactly
   `golang:<root toolchain>-trixie` at the digest `images/parent-pins.json`
   records for `.pins["golang-builder"]`;
4. `script/test/image-sources` (`check_recipe_parents`): the same `FROM` must be
   the reference the parent inventory binds to the stage;
5. from #187 slice 4: every requirement the two `go.mod` files share is at the
   same version, so MVS cannot raise a version in the root and make `avm-pin`
   link a different decoder than the image compiles.

Both helpers satisfy all five. `rust-dev` has since slice 4a of #232, whose writer
imports it. The `go-dev` layer's helper was deliberately self-contained while only the
reader existed (`#249`); `#252`'s writer imports its `closure` package, so the root now
carries the same `require v0.0.0` + local `replace`, link 5 applies to it too, and
`internal/vendordrift` compares both copies byte for byte and states link 5 offline for
both modules — the shell gate below states it as well, which is one fact measured from
two harnesses (the Go one also runs in `--guard-only`, where this shell gate does not). One shell function, `check_helper_stage` in
`script/test/example-layers.sh`, holds 1–3 for both layers rather than one copy
each.

The compiler pin is a parent image like the base: `images/parent-pins.json`
carries its digest, its platform manifests and their reviewed provenance, and
`script/dev/refresh-parent-pins.sh golang-builder` refreshes it. Its *version* is
not a selection: the refresher derives the tag from the **root `go.mod`
toolchain**, so a compiler bump is a coordinated edit of `go.mod`, the inventory
and the recipe, and link 3 fails until all three agree. The build reads only those
committed bytes — the recipe's digest and the pinned `FROM` — and resolves nothing
at build time.

Logic shared with `./internal` (OpenPGP, archive hashes) is duplicated
deliberately. When agent-vm accepts named build contexts
([agent-vm#627](https://github.com/gregwebs/agent-vm/issues/627)), examples can
move to the host cross-compile.

**Fixture seams in a shipped binary are a build tag, not a flag.** A ported
example helper must expose suite-only inputs — the reviewed trust it checks
against, the upstream it fetches from, the program it runs a bootstrap with —
without letting the binary an image ships honour any of them. So those inputs
live behind `//go:build example_fixture`: the fixture grammar, the seam values
and the code that reads them are compiled only into a build that says so on the
command line (`script/build/example-helper.sh --fixture`). A seam that exists
only in a differently built binary is stronger than a flag a build argument
could reach, and the layer's builder stage passes no tags at all, which
`script/test/example-layers.sh` asserts. The shipped binary's own test builds
both variants and requires every seam name to be absent from the shipped bytes
and from its grammar, so a seam that leaked is caught even if nothing calls it;
the test fails if the fixture build stops carrying the names, so the absence
check cannot pass vacuously. `avm-pin`'s plain "suites only" flags remain
acceptable only because `avm-pin` never ships.

**Parity bar.** A port keeps exit status and meaning. The existing harness runs
against the Go program and is the oracle. Output text is frozen only where a
consumer parses it. ADR 0004's byte-level differential parity is not required
for new ports.

**A ported staging writer is writer-only code.** `avm-pin gopls` (#252) stages the
go-dev closure the way `avm-pin rust-toolchain` stages the rust-dev one, with one
difference that matters: the *resolution* commands (`go get -tool`, `mod download`,
`mod edit`, `mod tidy`, `mod verify`, `mod tidy -diff`) and the host/toolchain overlay
that makes them correct live in `internal/goplsstage`, which is never compiled into the
image, not in the layer's `closure` package. The layer holds what both sides must agree
on — the canonical wrapper, both sums, the adoption restriction, the notice layout, the
signature projection and the record's write shape — and the writer calls it before its
first cross-build rather than re-deriving a selection of its own. The two offline
Linux builds and their build-info proof are `install.Build`, the same call the image's
`install` makes, so a flag cannot differ between them. The fixture origin is a build
tag, not a flag, for the reason D1 gives — the stager's suite drives a
`-tags example_fixture` binary and the shipped one has no grammar for it.

**A ported reader has two implementations until the Python is deleted.** The
go-dev example was in that state for its reader (`#249`): `go-dev-helper check`
shipped in the image and the Python reader it replaced stayed host-only as the
oracle, compared case by case in `script/test/pinsuite/goplsclosure` with floors
and a case counter, and with each difference declared by name. `verify-installed`
joined it in `#250`: the image's `--network=none` verifier runs the Go verb, the
native verifier bundle ships the Linux-target binary instead of a copy of the
Python reader, and `script/test/pinsuite/goplspins` ran both readers over the
same installation on both targets, with the two defects the Go verb fixes declared
as divergences and asserted from both sides. Python was the only installer there
until `#251`, so the layer's apt line carried `python3` until then. `#254` deleted
the Python reader, its stager and the frozen shell writer, which ends the
arrangement for the go-dev example exactly as `#245` ended it for rust-dev: those
suites assert the Go programs' own behaviour, frozen on a fixed date, and each
header states what such a drift can no longer be caught by. `#187
slice 2` moved the rust-dev layer's `check` and `verify-installed` to its Go
helper, and slice 3 (#231) moved `install` as well: the Go helper now fetches the
seven pinned URLs, preflights the archives with `ulikunitz/xz` `SingleStream` and
runs rustup, so zero Python runs in the `rust-dev` image build and `python3`
leaves its apt line. The Python reader stayed on disk, byte-identical and never
mounted into a build, as the host-only oracle until slice 4b of #232; #245
deleted it. Slice 4a
already moved the *writer*: `avm-pin rust-toolchain` stages through the layer's
`toolchain` package, imported by the root module through a local `replace`, so the
maintainer's writer and the image's installer compile one library. That import is
what makes the root's `vendor/` carry a copy of the layer's source, so
`internal/vendordrift` compares the two trees byte for byte offline, and the
module's import boundary (`os/exec` and `net/http` in one committed list) replaced
the Python audit hook as the statement of what the writer can reach.
Two implementations of one rule set is a hazard, so the overlap was held as a
*differential* while both existed: both readers ran over the same bytes on every
host gate, and a differential `install` row ran both from the same fixture bytes,
with the Go side driving the real HTTP client through a harness-owned loopback
listener. A disagreement failed the gate, and it was a stop reported on the issue,
never reconciled in code. #245 deleted the Python, which ends the arrangement: the
suites now assert the Go reader's own behaviour, frozen on a fixed date, and each
suite's header states what such a drift can no longer be caught by. The remaining
self-check is `TestImportsAreReviewed` and the vendored-copy drift gate — static
statements about what the shipped binary compiles, not comparisons of behaviour.

**A TOML decoder is chosen by measurement, not by name.** The pin reader's TOML
target is **TOML 1.0 with strict table semantics**, because that is what decides
the bytes in a build: Debian trixie's Python 3.13 in the image, Python 3.12 in CI,
and rustup's own parser. The vendored decoder is `pelletier/go-toml/v2` v2.2.4.
Measured on the nine grammar vectors, every release from v2.0.8 to v2.4.3 matches
TOML 1.0 with strict tables on all of them but one: they accept the TOML 1.1
`\e` escape. `BurntSushi/toml` was rejected on measurement rather than taste — it
lets a later key extend an already-sealed inline table, which is a *semantic*
acceptance, and v1.4.0 also switches to TOML 1.1 when `BURNTSUSHI_TOML_110` is in
the environment.

The `\e` acceptance is a declared deviation from TOML 1.0, and
`TestTOMLGrammar/escape-e` pins the behaviour it accepts (the document decodes, and
the value is `U+001B`) rather than describing it. The measurement was taken with
`tomllib` as the reference column, probed rather than version-sniffed, because
`tomllib` is TOML 1.1 from CPython 3.15. That reference is gone: #245 deleted the
Python reader, so the column is a committed claim. A go-toml upgrade that starts
refusing `\e` still fails `TestTOMLGrammar/escape-e` and the pins suite's P4 row;
what is gone is the second implementation's opposite verdict and the measurement
that was taken from it. The same measurement found a second, independent
reference deviation,
ruled **P5** on #230: `tomllib` accepts an integer beyond ±2^63, which TOML 1.0
requires to be an error. Go refuses it, which is also what the producer does —
`settings.toml` is written and read by `rustup`, through Rust's int64 `toml`
crate — so the Go reader agrees with the program that opens the file. P5 is its
own entry because P4 was scoped to grammar that varies by Python version; this
does not vary. While the reference existed the row asserted both directions, so a
`tomllib` that started enforcing int64 would go red and the declaration would be
deleted rather than inherited. That second direction died with the reference:
after #245 P5 is a one-directional assertion over Go's refusal
(`TestTOMLIntegerRange`, and the pins suite's frozen rows for the two ends of the
range) plus this argument. A limit that moves past either endpoint is red; a
change strictly inside the range is unwitnessed, and so is the second
implementation's verdict on the same document.

**Conventions for new commands.** Arguments are parsed with go-arg and logs go
through slog, vendored like `yaml/v3`. Every HTTP client goes through
failsafe-go behind one internal package that checks status codes; a readiness
probe talking to its own loopback server is not a client of that package.

**Build egress.** A `recipe-contract` subcommand that acquires bytes, whoever
invokes it, does so through `internal/fetch`, which owns the retry, status and
redirect policy, and fetches only the URLs its pin names — never a URL composed
from a version, a mirror or a dist-tag. A subcommand that acquires nothing
fetches nothing.

Egress this rule does not govern includes:

- **A package manager resolving its own graph.** `pnpm install
  --frozen-lockfile`, `npm install -g <pkg>@<version>`, `apt-get` (a [Floating
  distro input](../../CONTEXT.md)) and a `FROM` pull use the tool's own
  transport. Whether that input is pinned is a question about that tool's
  mechanism — a lockfile where there is one, a digest where there is one — and
  not something `internal/fetch` can supply. Where none exists yet, as with
  `install-copilot.sh`, that is the pinning gap [#42](https://github.com/gregwebs/agent-vm-images/issues/42)
  already tracks.
- **An example layer's install step.** An example layer is the image's own
  content, not a build helper: `agent-vm image build examples/layers/X` assembles
  a user's image from a recipe that fetches what that image installs, so its
  install step may download. #187's slice 3 moves that fetch into the example's
  own `internal/fetch`, keeping one attempt, Python's bounds and no redirects;
  slice 3 (#231) landed that. Its bounds are the pin's: seven canonical
  rust-lang.org URLs recorded in `data/rust-toolchain/pin.json`, one digest and
  one OpenPGP signature per archive, a 300 s per-request deadline, a 30 s
  inactivity bound, size caps per kind and status 200 only, all verified before
  anything is extracted or executed. The recipe's *build* steps acquire nothing:
  the helper module is vendored and compiles under `--network=none`.
- **A build step from before this port**, which still downloads with whatever
  it always did — `download.sh`, `curl`, a package manager, an interpreter's
  own HTTP client — for example the vendored Claude, Codex and OpenCode
  installers, Pi, `install-zellij.sh`, and the example layers. The order list
  replaces what can be replaced. A vendored upstream script stays vendored, and
  the example layers stay self-contained, so not all of these become Go.
- **A readiness probe** speaking HTTP to a server the program itself started on
  the loopback interface. That is not a fetch and has no pin.
- **A maintainer program.** A *pin writer* fetches the upstream bytes it is
  pinning — that is its subject, not a side effect — and the bump scripts
  resolve dist-tags with `curl`, `npm view` and `pnpm view`. They do not all use
  `internal/fetch`: `avm-pin` shells to `gh attestation download` and `cosign
  verify-blob`, which carry their own transports. What bounds them is review of
  their diff, not this rule.

**Resolved gap (#215).** `install-artifact` and the pin writer pass
`--custom-trusted-root` to their `gh attestation verify` calls, pointing at the committed
`images/artifacts/gh-trusted-root.jsonl` whose SHA-256 the gh pin records. The
digest is verified before the archive is fetched and symlinks or malformed roots
are refused, so verification is hermetic and reads only committed bytes; `gh`
does not refresh the Sigstore trusted root over the network. The pin writer
validates and hashes the same committed root and passes it on its pin-time
verification.

**Order.**

0. Restructure into the root module and switch to host-only delivery, with no
   behaviour change.
1. Pin pairs, each verifier together with its pin writer: artifact, Claude,
   Codex, agy.
2. dsh, OpenCode and the pnpm bootstrap. OpenCode's two install entry points
   ([#219](https://github.com/gregwebs/agent-vm-images/issues/219)) complete the
   item; `probe-opencode.py` is not part of it, for the reason recorded below.
3. The pnpm project module and Pi. This rescopes #62–#65 to Go instead of
   writing Python that would be deleted.
4. Example layers.
5. Release and CI.
6. The remaining maintainer programs.
7. The test harness.

Each component's harness moves in a follow-up after the component passes the
existing harness in Go, so the port is never checked by tests written alongside
it.

**Black-box pin suites.** A ported component's suite lives in
`script/test/pinsuite/`, one package per suite -- plus, where the fixture has to be out of the
rows' reach, a `fixture` subpackage, as `dshpreparelock` and `dshupgrade` have since #284 -- over `pinsuite/harness`
— the fixture bytes (tar/gz/xz, ELF headers, a throwaway gpg signer) and the process
plumbing. `harness` imports nothing under `internal`: a suite must be able to
fail because the program is wrong, and must never pass because a helper agreed
with it. Every path a suite hands a program is absolute and symlink-resolved,
because the wrappers `cd` to their own checkout first.

A suite that needs synthetic release bytes shares its builder with the suites
above it through `avm-test`, which the shell suites reach at
`script/dev/avm-test.sh`. `write-fixture --tool agy` writes one staged release through the
real writer and copies the closure out; `write-fixture --tool claude` synthesizes a
committed-shape closure instead, because a fixture closure is signed by a throwaway
key the review has never seen. `script/test/pinsuite/agentversions` feeds its bumper
from both, so the bytes the bumper is driven with are the ones the suite holds a
writer to — not a hand-written lookalike. The Claude suite's `keygen`, `elf`,
`closure` and `two-primaries` verbs are the same builder its cases call, so
`script/test/claude-installer.sh` and `script/test/vendored-installers.sh` need no
Python fixture either. The Codex suite adds `write-fixture --tool codex` (a
synthetic closure, because a fixture's evidence cannot come from a real cosign
run) and `write-installer-fixture --tool codex`, which its hook and
vendored-installer suites mount and `script/test/pinsuite/agentversions` serves from.

**The pnpm bootstrap is Go.** `recipe-contract pnpm-bootstrap|pnpm-verify|
pnpm-extract|pnpm-pin-version` replace
`images/pnpm/{bootstrap,verify,read-pin-version}.py`, which are deleted.
`images/pnpm/` keeps its reviewed inputs plus what the recipes actually install
and run from it: `launcher.sh` is installed as `/usr/local/bin/pnpm`,
`node-version-check.js` is executed once by the bootstrap, and
`verify-pnpm.sh` is the entry point the recipes mount. `images/install-pnpm.sh`
and `images/pnpm/verify-pnpm.sh` stay shell as those entry points, resolving
`RECIPE_CONTRACT_HELPER`, then `AGENT_VM_CONTRACT_DIR`, then the fixed build
mount.

The bootstrap is an installer: it fetches the pinned archive through
`internal/fetch` and nothing else. That means the hermetic suite cannot shim a
downloader onto PATH any more, so `pnpm-bootstrap --fixture-archive
ABSOLUTE_PATH` names the bytes it would have fetched, and the download branch
itself — statuses, retries, ceiling — is proved by driving a fake transport
through the real client. An unreadable fixture archive is a refusal that leaves
no destination behind, which is the case the harness names.

The certification the shell entry point used to spell out (the exact report, the
exec-target access audit, the five policy defaults) is `pnpm-verify --certify`,
because its `pnpm: …` diagnostics are quoted in documentation and read in build
logs; a child that fails keeps its own status and stderr. Bare `pnpm-verify` is
the distribution audit the dsh hook re-runs around its own health gate, and the
same verb over `--prefix/--commands/--node/--source/--fixture-root` is what the
host manager authenticates with, so host maintenance has no second copy of the
pin, digest, member or package rules. `pnpm-extract` is that host acquisition
boundary, and it is in scope of build egress above: with `--download` it
fetches the pin's own URL through `internal/fetch`, and with `--archive` it
authenticates bytes the caller already holds. Neither path skips the pin.

**The pnpm harnesses are Go (#211).** `script/test/install-pnpm.py` and
`script/test/pnpm-runtime.py` are deleted. The bootstrap suite's fifteen cases
live in `script/test/pinsuite/installpnpm` over `pinsuite/harness`, importing
nothing under `internal`: it builds the composed helper through the same
`script/build/recipe-contract.sh --native` adapter and takes a private copy
under the publication lock, keeps the `pnpm-bootstrap --fixture-archive
ABSOLUTE_PATH` seam and every case name, and asserts that a refused fixture
archive leaves no destination behind. `script/test/install-pnpm.sh` and its
`contracts.sh` slow-loop entry are deleted.

The in-image runtime matrix is `avm-test pnpm-runtime`, built by
`script/test/pnpm-runtime.sh` for the image's Linux architecture and mounted
read-only with the checkout. It carries its own fixture registry, package
builder and precedence assertions instead of running Python or calling a
recipe-contract helper inside the container, so the shipped image gains no
build helper; the shell wrapper is only the docker, uid and platform
orchestrator. The Go fixture duplicates the registry and precedence
logic of `script/test/fixtures/pnpm/{registry,scenarios,make-packages,precedence}.py`
while the other Python suites still import those files.

**The dsh probe and three of its four hooks are Go (#184).**
`recipe-contract dsh-probe` replaces `images/tools/dsh/probe-dsh.py`, which is
deleted. It keeps the source job: monotonic deadlines, a private session,
bounded concurrent capture of both pipes, the token handshake, the TERM-to-KILL
teardown that proves nothing survived, and the Linux listener-ownership proof
through procfs. The ownership proof still fails closed on Linux or in
production, and only an explicit non-Linux fixture host records a skip. Its
fixture inputs are flags (`--fixture-child-env NAME=VALUE`, `--fixture-exec-tmpdir`)
and it reads no *fixture* variable of its own: the child allowlist still forwards the
`PATH`, `LANG`, `LC_ALL` and `TZ` a real `dsh` needs from outside, and it sets every
other name itself. The gate above it reads no fixture environment either (#264, slice 4
of #213): `dsh-verify --fixture-child-env NAME=VALUE` is its only channel,
`verify-dsh.sh` forwards its caller's argv with its own flags last so a caller word can
add that seam but never redirect the payload, the command, the status record or the
helper, and the pin suite `script/test/pinsuite/dshverify` drives every web row through
it, asserting that its own case arrived and that the executed row set is still the five
it names. One rule
decides both programs: a production capability refuses the input instead of ignoring it,
and the gate names that rule as soon as authorization reports the capability, before it
measures anything. Statuses follow one principle
there: a fixture seam is a well-formed request production cannot honour, so it is a
refusal (1), while a readiness or escalation bound only limits the run and is accepted
in production. Slice 4 keeps its declared limits: #194's intermittent `EPERM` in the
`sandbox-error` row is untouched; the gate's own `AGENT_VM_FIXTURE_EXEC_TMPDIR` read is
gone with no reader left anywhere, so `dsh-verify` can no longer name a fixture exec
temp parent for its probe (the driver's `--fixture-exec-tmpdir` and the suite's direct
probe rows are unchanged); and the harness itself moved to Go in slice 5.
`check-runtime.mjs` stays Node.

**The dsh gate's harness is Go (#265).** `script/test/dsh-verify.sh` and its three
fixtures (`install.py`, `web.py`, `dsh-verify-mutate-manager.py`) are deleted. Their
cases keep their names as Go cases in `script/test/pinsuite/dshverify`, over
`pinsuite/harness` and importing nothing under `internal`: the payload builder and the
web server are Go, and the committed `bin.js`, `oracle.mjs` and
`strip-cordis-overrides.mjs` stay JavaScript because the image build uses them too. A
suite that keeps executing the composed helper resolves a private copy
(`script/build/recipe-contract.sh --copy-to DIR`), taken under the publication lock
`images/recipe-contract/build.sh` already holds: with three suites publishing concurrently
under one `go test`, a reader that resolved the canonical directory could land in the
window between the two renames and find it absent. The destination is a flag with rules,
not a grant: it must not exist (the recipe creates it, and a failed copy removes only what
it created), it may be neither inside nor around the composed directory, and a
caller-supplied context is copied through `build.sh --copy-only`, which takes that same
lock on the directory being copied. Three
rules the shell could not express are now structural: the case counter covers the whole
set (the shell counted only its web rows), it counts a case when that case *completes and
passes* -- a registration is not a case -- any skip fails the package, and a count below
the floor is red; a rotation (`-count=2` runs the package twice in one process) is graded on its own
roster, so one iteration cannot pay for a case the other lost; a `-run` selection fails
unless it is acknowledged, because a filtered run cannot report the floor and must not look
like one that did; and every absence is asserted at a
path through `os.Lstat` rather than by reading a file, since a missing record and an empty
one are different artefacts, while a record a row requires is read through an accessor
that fails on a missing, unreadable or empty one instead of reading as "". #194's intermittent `EPERM` in
the `sandbox-error` row is a named case citing the issue, never a skip.

**The dsh preparation and install harness is Go (#266).** `script/test/dsh-prepare-lock.sh` is
deleted and 53 of its 54 cases keep their names in `script/test/pinsuite/dshpreparelock`, over
`pinsuite/harness` and importing nothing under `internal`; the 54th (`refresh-noop`) repeats
another's argv and assertions exactly and is dropped rather than ported, #226's option-looking
prefix is a case that freezes today's defect instead of fixing it, and six harness controls are
the last: the package's own skip scan, which reads the syntax tree so a skip cannot hide in a
method value and refuses a `reflect` import by its decoded path; the control over that scan; the
control over the manager record's binding; the store-recording control; the recovery-validation
control; and the containment control over the names a case may say. 58 product rows and six
controls, 64 in all, graded against that roster every rotation, and a run that grades no rotation
at all is a failure rather than an empty pass.

Three of those controls exist because the first attempts at the same assertions compared outputs
of the code under test with other outputs of the code under test, and the last round of that
comparison was spelling. The fake manager parses its own argv the way a manager does -- options
stop at `--`, `--opt VALUE` and `--opt=VALUE` are one option, the last occurrence wins, a trailing
option with no value is refused rather than keeping the earlier one -- and records the store it
would use. Which scratch is this invocation's is not a driver value either: the manager records
every child the invocation created under the fixture root the suite owns, links included, and
resolves it, so HOME, the four XDG roots, TMPDIR and the store are each required to be inside that
one child as spelled, as resolved *and* free of a link -- a `store` or a `cache` that is a symlink
to a shared directory keeps its spelling and changes where the bytes go, and a decoy scratch link
is refused by name rather than certified. The store's shape is recorded too: absence is the ordinary
reading, because the manager records its facts before it writes anything, a directory is the store
it made, and anything else -- a regular file, a hardlink to one, a special file -- is refused
because a private store is a directory pnpm creates at that path.

Each rule has the row that only it can refuse, and the pull request's table says so.
`TestStoreRecording`'s `home-normalised` (`<scratch>/./home`) and `store-wrong-sibling`
(`<scratch>/cache`) are the two spelling witnesses: their resolution is this invocation's own, so
deleting a spelling comparison accepts them. `home-wrong-sibling` and `home-elsewhere` are refused
by the resolution and link rules instead. Two shapes are named for what they are rather than for a
spelling alone (#283): `hardlinked-store` is a hardlinked regular file at the store path -- not a
link, inside the scratch, and refused because a private store is a directory the manager creates
-- and `home-parent-link` is an in-tree HOME whose parent is a link resolving to the private HOME,
which the exact-spelling rule refuses even though its resolution is the expected one; a
resolution-only rule would accept it, which is why the row asserts the resolution first.
`TestRecoveryValidation` is the recovery rule, `TestFactBinding` the record-binding and shortfall
rule, `TestFixtureContainment` the containment rule over case-relative names, and `TestSkipScan`
the no-skip scan. The install-layout rows carry both private-manager shapes: `install-private` the
package (`node_modules/pnpm`) and `install-bin-private` the `.bin` entry with no package behind it,
each naming the path it planted.

The check is not a step a row remembers: `checkManagerState` is the only statement of the
private-state rule, `runEntry` and `startEntry` run a shipped entry point and check it, `Entry.Wait`
checks before a row can see a result, and every *accessor* that returns manager evidence --
`Calls`, `Call.Value`, `Call.Facts`, `InstallCall`, `Env`, `EnvValues`, `RequireSeed`,
`RequireCalls`, `RequireResolutionFlags` -- calls the validator first.

Since #284 the fixture is a package of its own, and the boundary buys exactly three things. The
issue's two in-package expressions, `os.ReadFile(c.envLog)` and `p.process.Wait(t)`, do not compile
in the row package; no value the fixture's API returns is the manager's record, a record path or a
process, and `go doc ./script/test/pinsuite/dshpreparelock/fixture` shows no field, no method and no
function of that shape; and the manager's four record destinations are baked into the program the
fixture writes rather than read from the environment, so no case can point a record somewhere the
validator does not read. What keeps those three true is a compiled control, not a convention:
`fixture/testdata/bypasses` holds the two expressions and the fixture's own test requires the build
to fail naming `c.envLog` and `p.process`, while `fixture/testdata/rows` holds an equivalent correct
row the same machinery must build -- so the control cannot pass over a build that never ran.

What the boundary does not buy, so no later reader takes it for more: a row is trusted Go in the
same process. It can build an absolute path of its own, enumerate a temporary tree, read a file with
`os.ReadFile`, or `os.FindProcess` the pid `Entry.Pid` reports, and the evidence the rows compare is
deliberately path-shaped -- `Env`, `EnvValues`, `Call.Value` and `Result.Report` return the HOME, the
working directory and the prefix because every case is about where a manager wrote. The boundary
makes the accident impossible: a row cannot reach the record through the fixture, by an in-package
field, a name it did not choose or an environment variable it set. A row that decides to go around
it is a review finding, not a compile error. The same holds for the source scan this replaced: it
was deleted rather than repaired, because a scan for "who calls the harness" cannot be made sound.

Slice 2 is the same shape for `script/test/pinsuite/dshupgrade/fixture`, and the two controls are
named together because they prove different things. `dshpreparelock/fixture` proves that a row
cannot reach a manager's record unvalidated: its `testdata/bypasses` holds the issue's
expressions and the build must fail naming `c.envLog` and `p.process`. `dshupgrade/fixture`
proves that a row cannot reach a case's root, a case name, a record destination or an
environment seam through the fixture's API:

- `caseFixture{root: …}`, `casePath{relative: …}` and `suite.root = …` are compiled *into the row
  package's namespace* by `go build -overlay`, and the build must fail with exactly
  `undefined: caseFixture`, `undefined: casePath` and `undefined: suite` -- the types are not
  exported, so the compiler says only that the names are missing, and the control requires that
  diagnostic set exactly. A second checked-in file with one unrelated missing identifier is the
  negative control: the same exactness rule must reject it.
- a case file is named by a case-relative name (`Write`, `Append`, `Read`, `Remove`, `Mkdir`,
  `Absent`, `Present`, `Mode`), and a place in an argv word, an environment value or a working
  directory by `Name` or `Marker`; every name is resolved at use by the same
  `EvalSymlinks`-resolved, prefix-checked rule, which refuses an empty, absolute, `..` or link
  component. A name with a `..` component is refused *by name*, so the rule the docs state and the
  rule the code applies are the same sentence.
- the constructor refuses a case name that is empty, absolute, contains a separator, is `.`/`..`,
  is one of the suite's own directories, or is already a link in the suite root -- before it
  removes or stages anything. An earlier version joined the caller's name and deleted the result
  first, so `New("../<directory>")` recursively deleted that directory; the same defect was in
  `dshpreparelock/fixture` on `main` and is fixed here with a control in that package.
- the event log, the capture, the fake docker state and the markers are written into a record tree
  outside every case root, under names no case-relative operation resolves, and are read only
  through accessors. Every environment name the fixture composes is reserved and refused by both
  the case-level and call-level setters when the row writes it, and the list is checked again where
  the environment is composed, so a row cannot point the recorder somewhere `validate` does not
  read (a redirected `DSH_TEST_LOG` was a green run over an empty log), and cannot remove one (an
  absent log reads as "no events").
- the run's outcome is opaque: a row reads its status, its output and the evidence accessors,
  never its events, a record's bytes or a process.

The residue is shared, and it is still the reason neither control is a confinement claim: a row is
trusted Go in the same process, it can compose an absolute path and call `os.ReadFile` on it, and
the owner's retained directory, the copy log and the destinations a publication reported are
deliberately path-shaped because every case is about where the product wrote. What each boundary
buys is that the accident cannot happen through the fixture, and that the two suites' evidence
readers start at a validator; a row that goes around it is a review finding, not a compile error.
A row that needs a piece of evidence no accessor returns needs a new accessor, and the validator is
where the accessor starts.

Each call's record is a terminated block, written before the work so a call the envelope kills still
has one, and the block count must equal the number of invocations: a call whose environment was
never recorded fails there instead of passing unchecked, and the shortfall is reported as a whole
sentence rather than with a negative count. What a call learns later -- the payload it installed --
is recorded in a fact block that names that call, and the parser accepts it only inside that call's
window, once per call, once per key: a fact whose call's successor is open, or whose window has
closed, is refused rather than attributed to a neighbour. For the *last* call there is no
successor marker, so its facts are validated against the record's shape and not against when the
process wrote them; that is a stated limit. The layout rows read `payload-manifest`,
`payload-bin-entries`, `payload-bin-symlink`, `payload-dir` and `private-manager` from the install
call's own facts -- the coupling a rename in the fake manager has to keep -- and `TestFactBinding` is
the control over the binding and over the shortfall wording. The two signal rows assert the one record
a killed call can carry, its working directory written before the work, because anything the manager
learns afterwards may be lost to the kill.

Everything real stays real: `project.py` and the shared module authorize and publish, the composed
helper runs the policy and the staged graph's validation, the committed `check-runtime.mjs` owns
the installed layout, and the status-3 row reaches an incomplete rollback through the real code
path (a read-only prefix makes the forward write and the restore fail). The one fake is the
package manager, confined to the fixture root, which keeps recording its argv, its environment,
the store it would use and the payload it installed, and stays a shell program because it is a
child of `run-pnpm.sh` and the property under test is what the driver and the envelope do with a
manager's argv, streams and status. `npm`/`pnpm`/`npx` on the child's PATH are still sentinels.
The suite carries a second knob the gate never sets: `AGENT_VM_DSHPREPARELOCK_WITNESS_STUB=1`
replaces the composed helper with a program that exits 0, so every case whose subject is that
helper must be red. A case that still passes there has no witness -- which is how two cases that
only asserted "exit 0 and write nothing" were found before either was run against the real helper
-- and the five cases whose subject runs *before* the helper (the entry point's own prefix, source
and contract-dir refusals) are witnessed by deleting that rule instead, as are the controls whose
subject is this package's own assertions.

**The dsh upgrade harness is Go (#267).** `script/test/dsh-upgrade.py` and its fake
`script/test/fixtures/dsh/upgrade-tools.py` are deleted. Each of the Python suite's 80 case
directories is a Go case in `script/test/pinsuite/dshupgrade`, over `pinsuite/harness` and
importing nothing under `internal`, and five controls make 85, graded against that roster
every rotation; P1-P6 are named cases and the 20-cell rollback matrix is counted per
rotation. The fake is one multi-call Go binary; docker and python3 still hand over to the
consumers' self-test's Python fakes, because those are the one model of the focused gate's
daemon and python3 is a prerequisite of the subject until #62. A call the fake refuses is a
violation that fails the run, so a refusal row cannot pass on a fake's own exit 1. Before
the deletion a frozen parity harness compared every one of the Python suite's 88 invocations
with the Go suite's -- inputs and outputs, byte for byte after a stated normalisation, per
rotation -- and was deleted with the Python: it was a port-time instrument, not ADR 0004's
byte parity, and nothing re-checks the fixture against an independent one now.

`recipe-contract dsh-install`, `dsh-prepare-lock` and `dsh-verify` replace the
policy in `images/tools/dsh/{install-dsh.sh,prepare-lock.sh,verify-dsh.sh}`, which
remain as entry points that resolve the composed helper through the shared
project module's `contract-dir` verb; `prepare-lock.sh` and `verify-dsh.sh` pass
their caller's argv, while `install-dsh.sh` names the container's environment as
flags. That is a deliberate divergence from `install-pnpm.sh`, which falls back to the
fixed build mount: `dsh-verify.sh` must never execute a helper from a fixed mount, and
its suite proves a decoy there is never reached. Exit status and diagnostics are
the predecessors': usage is 2, a refusal is 1 on stderr, and a child keeps its own
status and its own bytes. One status is the gate's alone: `verify-dsh.sh` and the helper
it execs both refuse `-h`, `--help` and `--version` at 2, with the usage text, because a
gate's zero means the payload was verified; the entry point refuses those words first, so
the answer does not depend on a helper it has not located. The fixture seam's words are
the parser's, not a second grammar's: its value is a type whose `UnmarshalText` calls the
package's one grammar (`FixtureChildEnvEntry`) and appends, so the parser itself requires
a value (`missing value for --fixture-child-env`), an unusable one is usage, and
repeatability survives. Two differences are deliberate and tested: an install hook
collapses a preparation failure to 1, as its `*) exit 1` did, and a fixture input in a
production probe is a refusal (1), while a readiness or escalation bound is accepted
there because it only limits the run. `dsh` still needs `python3` at install time,
because `project.py` is Python until #62.

**Ordering in the entry points.** `contract-dir` now runs before the environment
guard, because the entry point has to locate the helper before it can exec it, and
`verify-dsh.sh` may not fall back to a fixed mount. That is deliberate: the guard
still authorizes the composed directory itself (it runs `pnpm-environment` from it)
and refuses the same environment, so the only change is that a hostile variable is
reported one process later than it used to be.

**The OpenCode build hooks are Go (#218).** `recipe-contract
opencode-prepare-lock`, `opencode-verify` and `opencode-verify-plugins` replace the
policy in `images/tools/opencode/plugins/prepare-lock.sh`,
`images/tools/opencode/verify-opencode.sh` and
`images/tools/opencode/verify-opencode-plugins.sh`, which remain as entry points
that name the container's environment as flags. The `.mjs` programs stay Node
because they are the plugin's own runtime, and
`images/tools/opencode/probe-opencode.py` stays Python deliberately: its bytes are
rendered into the released image's own self-certification, which runs with no
network and no mounts and cannot carry the composed helper, so porting it would
create a second implementation of one protocol rather than remove one (#185,
closed on that ground).

Unlike the dsh hooks, the two OpenCode gates do not execute
`images/recipe-contract/run-report.sh`: each runs its own report child. The
envelope's `timeout` puts the managed command in a second process group, which a
cancelled session cannot reach, so a hung `--version` left that child running with
nobody left to forward the signal — the dsh path is safe only because
`run-pnpm.sh` TERMs `timeout` while it is still alive to forward. Two consequences
are deliberate. The envelope's own resolution rule is reimplemented there: the
first PATH candidate that exists is the one run, so a present-but-unusable
`node` is refused rather than skipped for a later, working one. And
`AGENT_VM_CONTRACT_DIR` still locates the helper for all three entry points, but it
is a subcommand flag only for `opencode-prepare-lock`, the one verb that still runs
a shared envelope (`run-pnpm.sh`).

**The OpenCode install hooks are Go (#219).** `recipe-contract opencode-install` and
`opencode-install-plugins` replace the policy in
`images/tools/opencode/{install-opencode.sh,install-opencode-plugins.sh}`, which remain
as entry points. Neither addresses the network itself: the vendored installer keeps
OpenCode's own transport, and the plugins hook runs the manager through the composed
`run-pnpm.sh`, so build egress still has one owner for the download and the manager's
own for its graph.

Both entry points take the helper from `AGENT_VM_CONTRACT_DIR`, then the fixed build
mount, and refuse otherwise. There is no third step: a directory the caller names is
used as it stands, so a checkout names the composed directory its own adapter
published and a stale mount cannot decide which binary a gate tested. The OpenCode
black-box harness consequently names `AGENT_VM_CONTRACT_DIR` for the install hook the
way it already did for the gate.

Two rules were deleted rather than ported, because they could not decide anything: an
empty receipt path was already unreadable, so it already failed classification, and a
child environment that strips `AGENT_INSTALL_SOFT_FAIL` has nothing to clear by
setting it to empty.

One diagnostic changes, deliberately: a receipt with more than one classified
`transport download` line used to join the third field of every line into the absence
record, and now the first classified line names the code. `download.sh` truncates the
receipt and writes exactly one line, so no build can reach the difference; where the
predecessor joined `$3`, this takes the first matching line.

**The example-layer selector is `avm-ci layer-changes` (#189).**
`script/ci/layer-changes.sh` is the stable entry point over `cmd/avm-ci`; it
builds under the checkout's ignored scratch with `go -C`, so a caller's relative
argv keeps its meaning, and the binary resolves its checkout from its build
location as the retired script did from its own path. `script/ci/layer-changes.py`
is deleted, and its self-test cases are Go tests in `internal/layerchanges` over
a scratch repository. The workflow's `changes` job installs the `go.mod`
toolchain before running the wrapper, and its path envelope names the wrapper,
`cmd/avm-ci/**` and `internal/layerchanges/**`; a change under either source
prefix is a shared input that selects every layer. The example-layer CI harness
was ported in #384; see the entry below.

**The tool-layer upgrades publish through `avm-pin publish` (#262).** The five
upgrades — dsh, Pi, the bridge, the Antigravity provider and the OpenCode plugin —
stage in shell as before and end in `exec "$AVM_PIN" publish …`, an argv adapter over
`internal/publication`. The earlier decision here was that dsh's load-bearing surface
was the five-file transaction in `script/build/transactional-publish.sh` (superseded by #388) and that it
moved once, when every consumer did; #262 is that move.

`exec`, not a child call, is the rule and not a preference: with the shell replaced, no
trap survives and one process owns every window from the first backup to the exit. A Go
child under a trapping shell would leave P3–P5 — the windows between the child's return
and the decision — in the shell, and bash defers a TERM until its foreground child
exits, so those windows would be races between two processes. The shell keeps its EXIT
trap only up to the `exec`, for the staging failures that end the run before the
publisher exists, and the publisher disposes of the caller's scratch itself (a decided
outcome removes it; anything else retains and prints it).

`--owner` is a recursive delete driven by an argument, so the publisher removes a
caller's scratch only when the handover is proved: the script writes a fresh random token
into the directory (`script/build/publication-handover.sh`, mode 0600) and passes the same
token as `--owner-token`, and a directory whose marker does not hold it is reported once and
left alone, on success and on failure. **The threat is the typo, not a capability
boundary**: the marker is a bearer value and the caller runs the process, so a caller who
writes the marker itself is asking for the deletion. What the marker buys is that a mistyped
`--owner` keeps its contents and is named. The proof is content, never the shape of the
path, and the removal is then verified rather than believed (a symlinked spelling used to
unlink the link, leave the directory and report success).
Because the `exec` takes the caller's EXIT trap with it, every pre-publication refusal the
adapter returns also disposes of a proved scratch; a leak would be a directory nothing
names.

`script/build/avm-pin.sh` is the one owner of the writer's build line: `go -C` so a
caller's relative argv keeps its meaning, the `example_fixture` variant at its own
path, and PATH's `avm-pin` for a tree without `cmd/avm-pin` — the rule
`script/dev/upgrade-rust-toolchain.sh` applied inline, now shared by it, the four
`pin-*.sh` wrappers and the five upgrades.

At #262 the shell engine still had five consumers, and `internal/publication`'s
`consumers_test.go` then derived that set from `git ls-files` and required it exactly,
with an empty derivation red and `script/test/` (the engine's own harness) excluded by
name. That is historical behavior: #388 deleted the shell engine and its harness, and
`consumers_test.go` now requires an empty consumer set.

**dsh's upgrade policy is `avm-pin dsh-upgrade` (#263).** `images/tools/dsh/upgrade-dsh.sh`
keeps its path, its documented usage and its name, and becomes a locator: it resolves the
directory it stands in and `exec`s `avm-pin dsh-upgrade --project DIR …`. The grammar, the refusals that must
precede the native build (runtime injection, CI, the base pin, `--pnpm`), the invocation
scratch, both resolutions, the focused gate, the report and the publication are
`internal/dshwriter`; the publication is in-process through `internal/publication`, so the
five destinations are written by the same transaction as before without a second process
and without a handover marker — this program created the scratch, so it owns it outright.
`packageManager` is not restated there: the dsh project reader the composed helper runs is
its canonical owner, and the developer upgrade reports that refusal from `pnpm-lock check`.

`--project` is the locator's word and not part of the user grammar: the verb must know
which checkout it is upgrading because a suite runs the wrapper from a disposable copy,
and a caller cannot name a second one (the option is consumed before the grammar begins,
and a later occurrence is a usage refusal).

**The staging verbs stay children, and linking them is a build error.** `dsh-upgrade-stage`,
`dsh-cordis-overrides` and `pnpm-lock` run from the directory `project.py contract-dir`
authorized; the manager runs under `run-pnpm.sh`; `standard-node-consumers.sh`,
`prepare-lock.sh --refresh-lock`, `project.py`, `host-manager.py`, `git ls-files`, npm,
`resolve_npm_version` and `set_version_label` keep one owner each. `cmd/avm-pin` holds the
boundary with a `go list -deps` test: `internal/dshupgrade` appearing in the writer's
closure is red, because that package is exactly the policy the guard authorized for the
contract directory and for nothing else.

**One signal owner covers the whole run, including the children.** `internal/publication`'s
`Guard` installs the process's one `signal.Notify` before the first child, ends every child
process group and removes the invocation scratch on a signal (128+N, sources untouched),
and hands the same state word, channel and handler slot to the transaction when the
publication begins. There is no second notification in the program, and the transaction's
windows (P1–P6, R1) are unchanged by the handover. Two words decide, and neither is read
and acted on later: the outcome word says *what* is reported, and an ownership word
(`phaseChild → phaseSignalAccepted` or `phaseChild → phaseTransaction`) says *who* reports
it. A handler that loses the ownership word **records** the transaction's signal (CAS its
outcome word, close its interrupted channel) **before** it ends the child groups, and only
then lets the transaction roll back and end; an adoption that loses waits for the guard's
decision and writes nothing. A commit that won the word before the record still waits for
the termination to finish before it exits, so no status is reported while a KILL is
pending. The publication's work directory is created and registered in one operation, so a
signal before adoption removes it together with the owner scratch. A commit does not
snapshot a "terminating" flag at exit: it removes the scratch with notifications live (a
signal there is answered by the losing handler), then stops delivery, joins the watch
goroutine and drains one buffered signal synchronously — that signal ends the groups and
the decided status stands. A scratch creation is refused once the signal owns the run, so
no directory can be orphaned after the removal snapshot. The lifecycle's own design —
the ordering invariant, the scratch-creation rule and the sustained-survival witness — is
#278's subject; this PR implements and witnesses it, and a future defect there belongs in
that issue rather than a sixth round here. Child
groups are registered before they start (a counted start the handler waits for), a group
is signalled as a group under one lock and only dropped once `kill -pgid 0` says it is
empty, and a Go deadline ends the group the same way — a leader that was reaped cannot
hide a descendant, and a descendant cannot outlive the returned status. The grace is
eight seconds because the composed helper that runs a manager in its own group escalates
over six; a shorter outer grace would kill the helper before it finished, leaving the
nested manager alive.

**The locator's own build is excluded from "never pay for a compile".** On a checkout,
`script/build/avm-pin.sh` builds or incrementally rebuilds the writer before any argv is
parsed, so a refused invocation has already paid that build. The ordering rule the suites
hold is about the upgrade's children — the recipe-contract build, the manager, npm, docker,
git and python3 — and the host-checkout case of `pinsuite/dshupgrade` records zero of them
before a refusal. The
self-build is the price of one binary owning the policy, and it is stated here rather than
counted as a violation.

**Fixture seams reach an `exec`-ing entry point through the environment.** A flag is
how `avm-pin gopls` takes its suite-only inputs, and it works there because a suite
drives the program directly. These five are started by a shell entry point the suite
also drives unchanged, so a flag could only arrive if that entry point learned to pass
one — a production seam the tag exists to remove. `avm-pin publish` therefore reads
its seam list from `AVM_PIN_FIXTURE_SEAMS`, and the grammar and the code that reads it,
like `internal/publication`'s `example_fixture` file that installs the window and fault
seams, are compiled only into a `-tags example_fixture` build. The shipped build
carries no such variable and no such flag, which
`cmd/avm-pin/publish_seams_test.go` holds in both directions: the names are absent from
the shipped bytes and present in the fixture build's, and the shipped binary ignores the
variable a fixture run honours. A pause blocks until the delivered signal is recorded
and never on a timer (#248: the reader owns the atomicity).


**The release programs are `avm-release` (#190).** The sixteen Python modules
under `script/release/` are ported to `cmd/avm-release` and `internal/release`;
the existing shell entry points stay and resolve the host binary through
`script/release/avm-release.sh`. The binary keeps the existing curl child
interface for preflight and anonymous downloads because the release contract is
the argv/environment isolation those commands carry (and the fixture suite
observes `curl`), not a second Go HTTP client. A `release_fixture` build tag
scales only the resource caps for tiny OCI interface fixtures; shipped builds
carry the real caps and no fixture seam.

**The release harness is Go (#386).** The release interface and preflight controls
live in `script/test/pinsuite/release` over `pinsuite/harness`, importing nothing
under `internal`. This package's cases run serially; the pinsuite aggregate runs
packages concurrently, and this package is one of them. The package freezes a
roster of nineteen top-level cases and thirty-two named subtests, rejects a
filtered run unless `AGENT_VM_RELEASE_ALLOW_PARTIAL_RUN=1`, fails a run that grades
nothing, grades every `-count` rotation independently, and arms a permanent
`TestMain` tripwire whose `python`, `python3` and `python3.8` through `python3.20`
shims log argv and exit 97 before any case runs. The multi-call fake external
clients are one Go `faketools` binary installed through per-case shell launchers
that pass an absolute config path, because production sanitizes child
environments; no `syft` role is installed. The eleven Python harness, launcher and
fake-CLI files are deleted, and `TestDeletedPythonHarnessAbsent` holds their
absence on disk and in `git ls-files`. The fixture-repository census now covers
Python, shell and Go suite sources with a pre-deletion differential against the
Python oracle and reviewed exemptions, including the two forced #85 control calls
in the new Go test file. The Go scanner checks compound statement headers and
outer call arguments around function literals; its control snippets live in
`script/test/pinsuite/release/fixture/testdata/*.txt` and are copied into temporary
roots, so they are not sites in the scanned tree.

The interface suite installs a fixture `python3` role that checks production's
`render-released-agent-probe.py` invocation contract instead of running the copied
renderer. That stops covering renderer source breakage, a missing copied renderer
and a slow render in the interface suite; `render-released-agent-probe.py
--self-test` remains the renderer gate, and production `verify --boot` still
depends on Python. The fixture `msb exec` role validates the rendered probe and
fixture boot probe strings it receives. The Go trace2 reader is a deliberate
second implementation of the #88 `argv[1:2]` predicate and fails on a missing,
empty or malformed trace file. Traceback-absence checks also assert no Go crash
text. Per-call Python timeouts become the single accepted ten-minute
`harness.Run` bound. `MakeLayout` takes the graph from the product `content
inventory` command as the oracle did; the fixture package's independent digest
and size computation is only a cross-check assertion. The fsmonitor skip semantics
are preserved from the oracle: a missing builtin backend fails on CI and skips
with a recorded reason on a non-CI host, while an `fsmonitor--daemon` status
timeout skips on any host including CI. `contracts.sh` no longer invokes the
deleted wrapper suites and names the new acknowledgement variable;
`.github/workflows/release-transports.yml` invokes `avm-release.sh transports`.
`script/test/trace2_children.py` remains for `ci-boot-bind.sh`, whose mutants
still use it.

**The remaining maintainer programs are Go (#191).** `base-inputs`, the parent-pin resolver and refresher, `agent-versions`, the Chrome MCP updater, the Rust toolchain writer and `adopt-pi-bridge-pnpm` are now subcommands of `avm-pin` over `internal/baseinputs`, `internal/parentpins`, `internal/agentversions`, `internal/chromemcp`, `internal/rustupgrade` and a thin dispatch in `cmd/avm-pin`. The stable `.sh` paths (`script/build/base-inputs.sh`, `script/dev/refresh-parent-pins.sh`, `script/dev/upgrade-chrome-devtools-mcp.sh`, `script/dev/upgrade-rust-toolchain.sh`, `script/build/agent-versions.sh` and `script/dev/adopt-pi-bridge-pnpm.sh`) stay as thin locators, and `script/dev/parent_pins.py` and `script/dev/adopt-pi-bridge-pnpm.py` are deleted.

The four remaining shell-engine consumers moved to `internal/publication`: `internal/publication/consumers_test.go` now holds an empty reviewed consumer set, and the shell engine remained only for its own harness at the time of #191 (superseded by #388 below). The two staging writers keep their suite-only publication faults in the `example_fixture` build, and the parent-pin fixture's fixture-only stager command initially invoked Python scripts; #388 changes that seam to direct exec over committed POSIX shell stagers. The in-process Python parser/policy tables were removed with the Python module and replaced by Go tests in `internal/parentpins/model_test.go`; the remaining external harnesses stayed as the interface oracle and were tracked by the harness follow-up [#388](https://github.com/gregwebs/agent-vm-images/issues/388), blocked by #191.

**The remaining maintainer-program harnesses are Go (#388).** The six remaining harnesses are Go packages under `script/test/pinsuite/` over `pinsuite/harness`: `parentpins` (with a `tools/` fixture command), `baseinputs`, `chromemcp` (with `tools/`), `agentversions` (with `stubs/`), `upgradescripts` (with `npmstub/`) and `rustmaintenance` (with shared `pinsuite/rustfixture`), and the deleted Python/shell harnesses and fixture tools are `parent-pins.py`, `fixtures/parent-pins/tools.py`, `base-inputs.py`, `chrome-mcp-upgrade.py`, `fixtures/chrome-mcp-upgrade/tools.py`, `agent-versions.sh`, `upgrade-scripts.sh`, `rust-toolchain-maintenance.py` (#388).
- `T1`–`T5` parser/policy tables moved into `internal/parentpins/model_test.go`; exact oracle counts are preserved: `parentpins` 19 rows/19 refusals/83 unchanged, `baseinputs` 8 rows/18 refusals/42 runs, `upgradescripts` 13 publication rows, `rustmaintenance` 88 checks frozen `2026-11-25` (#388).
- Shared `pinsuite/census` grades each rotation's exact roster and counter map; `pinsuite/orderedjson` was promoted from dshupgrade; `pinsuite/rustfixture` builds the signed distribution with `harness.Signer`, `TarXZ` and `CopyTree` (#388).
- The Rust maintenance fixture gets a per-case `TMPDIR`, making the seven scratch checks real; the four vacuous Python `__pycache__` checks are replaced by one real full-snapshot assertion (91 to 88 checks) (#388).
- Each Go fixture command dispatches by basename, records every answered call and records a violation event on an unexpected invocation; each suite's run funnel fails on any violation regardless of product status (#388).
- Fixture commands build through `harness.BuildAVMPinFixture`, which returns immutable per-process copies; the shared build wrappers (`avm-pin.sh`, `avm-release.sh`, `example-helper.sh`, `avm-test.sh`) take a per-output directory lock and publish by atomic rename from a private stage (`script/build/build-publication.sh`), so direct wrapper callers cannot expose a torn binary (#388). Rust maintenance keeps its own `-trimpath -buildvcs=false -tags example_fixture` build after the import-boundary precheck (#388).
- Authorized production parity changes: `internal/parentpins/model.go` propagates the symlink/non-regular refusal for both `/etc/apt/trusted.gpg` and `/etc/apt/trusted.gpg.d`, and `internal/rustupgrade/rustupgrade.go` concludes the publication guard on every post-`StartGuard` return so invocation scratch is removed while status and diagnostics are preserved (#388).
- The parent-pin stager seam executes the script directly without a Python dependency; the six hostile stagers are committed POSIX shell files under `script/test/fixtures/parent-pins/stagers/` and copied per case to untracked `script/dev/parent_pins.py` (#388).
- `fixtures/rust-toolchain` is split: shared Python fixture files remain for the Python pins suite, while the Go maintenance fixture writes the same `dist.json` shape; `sandbox.py` is deliberately kept because it is out of scope and still referenced (#388).
- `script/build/transactional-publish.sh` and its harness are deleted; `internal/publication` owns the contract and `consumers_test.go` now proves the engine is absent and deleted harness names are unreferenced outside these historical lines (#388).
- `script/test/contracts.sh` covers the new packages through `harness_packages`; no workflow changes were needed (#388).
- The remaining `script/test/rust-toolchain-pins.py` Python suite and its fixtures are follow-up outside #388 (#388).

**The gopls closure harness is Go (#349).** The five Python suites that drove the
go-dev layer's reader, installer, stager and writer are now Go packages under
`script/test/pinsuite`: `goplsclosure` (68 cases in 13 families plus the deletion
guard), `goplsstage` (13 cases, 7 families, 60 frozen comparisons), `goplspins` (143
checks in 7 families), `goplsmaintenance` (138 checks in 30 families; 135 in 29 when
this host has no second Go compiler) and `goplswriter` (31 rows, 38 comparisons, 212
checks, SC-1 to SC-4). Each runs in the pinsuite aggregate of `contracts.sh` and
fails a `-run`-filtered invocation unless its acknowledgement variable says the run
is not a gate, because a floor is a whole-suite property. The fixtures they share
are `script/test/pinsuite/goplsfixture`: the synthetic module proxy and closure
builder, the writer repository and signal channel, the read-only tree remover, the
deletion guard scan, and the feasibility probe as `TestSandboxFeasibility`. The
gopls Python fixtures under `script/test/fixtures/gopls-closure/` are deleted; the
two frozen documents remain where they were, because they are the only record of
the last live comparison and their `VERIFIED_ON`/`VERIFIED_AT`/`FROZEN_TARGET`
values travel with them.

The OS boundary is `pinsuite/harness/confine.go`, which is exec-only; the suites no
longer claim its Linux view is an executable allowlist. The shared
`script/test/fixtures/deletion_guard.py` stays because the Rust toolchain pins suite
is still Python and imports it; the Go closure guard carries its own table and scan.
The deletion guard's on-disk absence and tracked-listing absence are now two named
rules rather than one shared sentence (#349). The go-example harness fixtures
(`lsp-smoke`, `fake-gopls`, `mutate-closure`, `input-digests`) are Go verbs of
`avm-test`, so `script/test/go-example.sh` starts no Python fixture; the native
`go-example.sh` harness keeps its own Python watchdog and canary-runtime probe.


## Considered options

- **Keep ADR 0004's byte parity.** Rejected: it cost a 213-vector differential
  runner and mostly protected output nobody parses.
- **Repository root as the product Docker context with an allowlist
  `Dockerfile.dockerignore`.** It would let the builder stage see `./internal`,
  but every `source=` path changes, a missed ignore entry sends `target/`
  (gigabytes) to the daemon, and two delivery paths remain to maintain.
- **Go source as a second named context.** This needs a composed staging
  directory on every build, with no benefit over passing the compiled binary.
- **Building examples from the repository root (`-f examples/layers/X/…`).**
  Rejected: it breaks the documented one-command `agent-vm image build` of an
  example directory.
- **A ratchet guard on remaining `.py` files.** Not adopted; review is enough.

## Consequences

- Every product image build needs Go on the client. Release reproducibility
  rests on the root `go.mod` toolchain and `-trimpath -buildvcs=false`, not a
  pinned builder image. ADR 0004 showed both paths produce identical bytes.
- ADR 0004's builder-stage digest guard and the image-compiler check
  (`recipe_contract_image_compiler`) go away for the product images. The
  example builder stages keep an equivalent guard.
- Python stays in the base image as a user feature. CI drops `python3` only
  after the harness port.

**The example-layer CI harness is `avm-ci layer-build` (#384).**
`cmd/avm-ci layer-build`, backed by `internal/layerbuild`, replaces the retired
shell runner (#384); `script/ci/layer-build.sh` is the stable wrapper and
`script/test/pinsuite/layerbuild` is the black-box suite over `pinsuite/harness`
that imports nothing under `internal`. The runner keeps the retired runner's
observable contract: phases, command argv, evidence file names and keys, exit
statuses, signal and cleanup ordering, and watchdog bounds. Its children
(`host-watchdog.py`, `network_requests.py`, `network-requests-egress.sh` and the
layer installers) stay where they were. The harness's suite-only timing seams
are compiled only into a `layerbuild_fixture` build:
`--fixture-egress-bounds` and `--fixture-egress-watchdog`; the production binary
keeps `DOCKER`, `LAYER_BUILD_EGRESS_RUNNER` and `LAYER_BUILD_SUPERVISED` and
ignores the retired `LAYER_BUILD_SELF_TEST*` variables. Named extensions and
divergences: `--flag=VALUE` is accepted; `--help`/`-h` exits 2; usage to stderr
now prints one `layer-build: <error>` line and the `avm-ci layer-build` usage
line, with no `--self-test` line; JSON inspect parsing in `docker.go`
reproduces the jq rules for accepted and rejected shapes while rendering arrays
and objects compactly and keeping exotic number lexemes, and multiple
concatenated JSON documents are rejected as malformed where jq evaluates each
document (top-level `null` is reproduced, not a divergence). Further named
divergences: `command.*` evidence lines use Go's shell quoting rather than bash
`printf %q`; `docker.go` is stricter about trailing-newline string values and
non-standard number literals (`012`, `NaN`) that jq accepted or rendered
differently, and it preserves number lexemes where jq normalizes them; the
checkout root is resolved physically rather than bash's logical `pwd` path; a
child's stdin is `/dev/null` rather than inherited; clearing `*.log` also
removes dot-prefixed `*.log` files that bash's glob skipped. Inherited ignored
SIGINT/SIGHUP dispositions stay ignored, matching bash, while a Go-built test
fake does not inherit `SIG_IGN` for SIGTERM during cleanup the way bash
children do; real `tee` keeps that behavior and no case depends on the
difference.
