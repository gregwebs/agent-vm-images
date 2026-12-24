# Image input policy: pinned parents

This is the canonical policy for the *external* inputs of every maintained image
recipe. It covers the base, the standard image, the copied base extension and the
layer examples. Payload, lock and toolchain ownership is separate and stays
with [dsh graph freeze](adr/0003-dsh-graph-freeze.md), [Go build helpers](adr/0004-go-build-helpers.md)
and the [ownership manifest](image-source-ownership.md).

## Binding policy

A **pinned image input** is an external input to an image-owned build or setup
operation whose selection and expected content identity are fixed in reviewed
repository data; a version selection alone is not a pin.
[`images/parent-pins.json`](../images/parent-pins.json) is that record. Every
maintained recipe names its parents literally, and the gate in
`script/test/image-sources` refuses a recipe, an inventory or a document that
disagrees with it. Nothing here is a floating tag, an implicit `latest`, or a
registry lookup during an ordinary build.

The one deliberate exception is a **floating distro input**: a package input from
an official Debian apt repository, which may change between builds with normal
apt authentication retained (see [below](#official-debian-apt-packages-may-float)).
A floating distro input is not a category that includes third-party apt
repositories, and it is not a pinned image input.

| Parent | Kind | Selected by | Provenance |
|---|---|---|---|
| Debian base | Docker Official Image | `debian:13-slim` + index digest | registry digest plus per-platform source revision |
| Go helper compiler | Docker Official Image | `golang:<toolchain>-trixie` + index digest | registry digest plus per-platform source revision, build fragment bound to the tag |
| Standard image | this repository's release | index digest only | GitHub attestation (metadata and index), source SHA, run invocation |
| Local base (`agent-vm-base:local`) | local build | local tag | committed [base-input manifest](#repository-base-identity-a-committed-input-manifest) plus a stamp the consumers compare |

Pinning does not establish that a release is safe. It establishes which identity
was selected and reviewed, so that a wrong or changed input fails loudly instead
of being adopted. Ordinary builds only verify the committed pins: no latest
lookup, graph regeneration, checksum refresh, silent fallback or image-owned
first-use download. Only the explicit maintenance paths below - a
[parent refresh](#maintenance-refreshing-a-parent), a
[release-artifact refresh](#maintenance-refreshing-a-pinned-release-artifact), a
[Codex payload closure refresh](#codex-standalone-payloads), an
[agy hash-only pin refresh](#the-agy-hash-only-artifact) and a
[Claude payload refresh](#claude-native-payload) - and the manual
[Roc release bump](#the-roc-examples-release-archive) may resolve and re-place a
pin. The writers among them write a reviewed proposal for a human to commit; they
never auto-adopt or auto-merge, and they refuse to run in CI. The Roc bump has no
writer: a maintainer runs its fail-closed procedure and edits the three `ARG`s. A
floating agent selection among them is cooled by seven days
([release cooldown](#release-cooldown)). Installs that a user or their project
triggers are outside this guarantee.


A wrong parent identity, wrong source, or digest mismatch fails. There is no
fallback to a tag: the resolver hashes the bytes it received and compares them
with the addressed digest, so a registry that serves different bytes is a
failure rather than a silent retarget. The same holds for a released example
parent: `examples/layers/*` address `ghcr.io/gregwebs/agent-vm-standard` by
digest, and a stale digest in a recipe, a README or the inventory is a gate
failure.

## Release cooldown

A floating agent release selection is cooled by seven days; the decision is
[ADR 0018](adr/0018-release-cooldown.md). `script/build/npm-pin.sh` owns
`AGENT_VM_RELEASE_COOLDOWN_DAYS=7` and the selectors every maintenance path uses
(`resolve_npm_version` for a dist-tag, `npm_cooldown_version` for a ceiling the
caller already resolved). The newest release at or below the channel's current
value whose registry publish time is at least seven days old is selected; a
stable ceiling excludes prereleases, a prerelease ceiling keeps its channel. If
no candidate qualifies, the run fails and the committed pin stays.

An explicit exact version is a reviewed selection and bypasses the cooldown.
agy is exempt: its updater manifest names only the current release and
`internal/agywriter` refuses any other (ADR 0012). This is a selection policy:
ordinary builds still read committed pins and never query a registry, and the
owning writer still authenticates the selected payload's bytes. Codex and claude
keep their own release channel as the ceiling (the GitHub release and the native
channel); the registry supplies only the publish dates.

The `rust-dev` guest image also applies Cargo's own release cooldown at runtime,
with `CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE="1 week"` and
`CARGO_RESOLVER_INCOMPATIBLE_PUBLISH_AGE=deny`. It is a guest dependency
resolution guard, not a pin-selection policy: image builds still consume
committed exact pins, the environment outranks project config, and an existing
`Cargo.lock` wins. `cargo install` ignores the cooldown, registries without
publish times are unaffected, and cargo older than 1.100 ignores both settings.

## What this guarantee is, and is not

The committed pin binds the *source identity and selection* of a parent. It does
**not** establish image-byte identity or authenticated artifact provenance for
what you build:

- Two builds of the same pinned sources can produce different image IDs: apt
  state and caches, platform, build arguments, Zellij overrides and a persisted
  build CA are all outside this identity.
- A base is not required to be byte-reproducible; a consumer that needs exact
  bytes must select and trust an immutable image ID separately.
- The local daemon store is trusted, and untracked files, file modes, empty
  directories, effective build arguments, Docker's exporter output and a recipe
  supplied through `docker build -f OTHER` are outside this guarantee. The normal
  `-f images/Dockerfile` path is covered, because the Dockerfile the identity
  mounts is the one the build used.
- The inherited base stamp is trusted, and so is the host-built `recipe-contract`
  helper the build receives as the `recipe-contract-bin` context. The helper is
  compiled outside the build, so the base manifest lists what `images/` contributes
  to it — the mounted wrappers and the recipe that runs the compiler — and not the
  implementation, which lives in `./internal` under the root module (ADR 0017). A
  change to that implementation moves neither the manifest nor the stamp. A forged
  or stale stamp cannot attest descendant modifications either; the stamp is a
  receipt the base wrote about its own sources, never authentication of the image.

Say "pinned parent" or "this base's sources", never "all inputs" or "same image".

## Official Debian apt packages may float

Only packages from official Debian repositories may float, and only with normal
apt authentication intact: HTTP to `deb.debian.org` is acceptable because the
Release files are signed. The extracted baseline in
[`images/apt-policy/`](../images/apt-policy) records the reviewed Debian
`URIs`/`Suites`/`Components` and `Signed-By` key path plus the shipped keyring
hashes. A future parent that changes that policy is a policy change, not a
refresh.

The exception covers *that* apt source set and nothing else: no third-party apt
repository or keyring remains in any maintained recipe. Node and the GitHub CLI
are [pinned release artifacts](#pinned-third-party-release-artifacts) instead,
and the optional Claude plugin payloads stay with
[#101](https://github.com/gregwebs/agent-vm-images/issues/101). No blanket
unauthenticated apt mode, no third-party exemption, no snapshot requirement.

### What the build checks, and what it does not

The base runs `images/apt-policy/check-sources.sh` as its first package step. It
is a **parent baseline** check: `debian.sources` must equal the committed bytes,
`sources.list.d` may hold nothing else, `/etc/apt/sources.list` may exist only
with no active source line, `/etc/apt/trusted.gpg` must be absent,
`trusted.gpg.d` must be exactly the listed keyrings, every listed keyring must
hash to `keyrings.sha256`, and no
active apt configuration may re-enable unauthenticated or insecure sources,
accept expired metadata, redirect apt at other source or key directories
(`Dir::Etc*`, `Dir::Parts`) or pull in further configuration (`#include`,
`#clear` are apt.conf(5) directives, not comments). Comments in the parent's
shipped configuration are not active policy. Any failure names the offending
path and stops the build.

The base re-runs the same checker immediately before its identity stamp, and
with [#96](https://github.com/gregwebs/agent-vm-images/issues/96) that is now a
statement about the *final* source set: no instruction adds an apt repository or
keyring after the first check any more, so the built image's apt sources and
keyrings are exactly the committed baseline. A future recipe that adds one fails
that second check as well as the gate below.

`images/parent-pins.json` still carries `apt_open_gaps`, and it is empty and
closed: it could only ever describe a third-party apt source or key
installation, so a refresh and the gate both refuse an entry rather than
compare it with a recipe. `script/test/image-sources` refuses the known
spellings of a new source, keyring or external setup endpoint in a maintained
Dockerfile or script — `/etc/apt` with any suffix (so COPY/ADD destinations
too), `sources.list`, `.sources`, `Signed-By`, `trusted.gpg`, the keyring
directories, `URIs:`, `Types: deb`, `Dir::Etc`, `apt-config`, plus the removed
instructions' own marks: `nodesource`, `setup22.x`, `cli.github.com` and
`githubcli` — matched case-insensitively and with any separator. It additionally
refuses a downloaded script piped into a shell (`curl … | bash|sh`, including an
`env`/`sudo` wrapper) and `nodejs`/`npm`/`gh` installed through apt, tokenising the
apt invocation instead of matching `apt-get install` as a literal (options before
the verb, line continuations, quoting, `:arch` qualifiers, globs and
`name=version` are all normalised first). Both rules cover every maintained helper
whose text is a program, not only `.sh` files. A recipe may not download an
archive and unpack it by hand: that installation surface belongs to
`images/install-artifact.sh`. The gate enforces this per Dockerfile instruction:
it refuses one instruction that both fetches an archive (`curl` or `wget` with a
`.tar.gz`, `.tar.xz`, `.tgz`, `.zip` or `.tar` name, or an `ADD` of an `http(s)`
URL) and, in that same instruction, runs `tar`, `unzip`, `gunzip`, `zcat` or
`bsdtar` with an `-x` flag. An `ADD` of a URL on its own is not refused by this
rule. Nor does the rule read bind-mounted scripts: the example layers' own archive
installers (`go-dev`'s Go and golangci-lint,
[`roc-dev`'s Roc release](#the-roc-examples-release-archive)) fetch and unpack
inside such a script after checking an `ARG`-pinned SHA-256. For those,
`script/test/example-layers.sh` is a text guard over the script — a non-comment
`sha256sum` token in each, and for `roc-dev` its first `sha256sum … -c` line
before its first `tar … -x` line — and the layer builds are what run them. The gate
also requires both `images/apt-policy/check-sources.sh` call sites — the baseline
before the first package step and the final set after the last one — so deleting
either is a failure rather than a silently weaker build.

An external image input must be a reviewed one: a `COPY --from=` or a
`RUN --mount=from=` has to name a stage declared in that recipe, a stage index, or
a parent image whose digest is in `images/parent-pins.json`. This ratchet is a
static regression guard over reviewed sources, not a sandbox for arbitrary shell:
it catches those spellings, not every construction that could write the same
state, and a construction that names none of them is still a review question.

There is no `apt-get upgrade` here. A parent-layer security update needs a
reviewed parent refresh (below) and a rebuild; rebuilding alone cannot update a
frozen parent, and a floating `apt-get install` needs cache invalidation
(`--no-cache`) to requery the archive. Do not claim a rebuild fixes a parent
vulnerability.

## Pinned third-party release artifacts

Node and the GitHub CLI are **pinned release artifacts**: exact upstream
archives whose per-architecture SHA-256, upstream URL and authentication
evidence are committed. The record and the rules are in
[ADR 0006](adr/0006-third-party-artifact-pins.md); the reviewers' entry points
are:

| Artifact | Selected | Committed identity | Evidence |
|---|---|---|---|
| Node (major 22, bundled npm/npx/corepack) | `22.23.4` | `images/artifacts/node.json`: `linux/amd64` and `linux/arm64` archive URLs plus SHA-256 | detached OpenPGP signature over `SHASUMS256.txt` against the committed release key and fingerprint |
| GitHub CLI | `2.103.2` | `images/artifacts/gh.json`: both archives, a committed Sigstore bundle per architecture, and the committed Sigstore trusted root `images/artifacts/gh-trusted-root.jsonl` pinned by SHA-256 | Sigstore attestation with an explicit repository, signer workflow, OIDC issuer and hosted-runner policy, verified offline against the pinned trusted root |

What an ordinary build proves: the pin parses and names both supported
architectures; its URL must be *exactly* the computed
`<origin>/v<version>/<filename>` (a `..` segment, a lookalike host, an extra path
segment or a query string is refused); the archive it downloads hashes to the
committed digest; for Node the signed manifest line matches that digest before the
archive is fetched, the signature verifies against the committed key and
fingerprint, and the archive's bundled npm equals the version the pin records; for
the GitHub CLI the pinned trusted-root digest is checked before the archive is
fetched, then the committed bundle verifies the archive with the pinned policy
and `--custom-trusted-root` against the committed trusted root *before*
publication, with the verifier taken from the staged tree; nothing is
extracted until every member has been preflighted, every link chain resolved and
every destination ancestor checked; nothing is published outside the declared
payload, a conflict anywhere in the payload is found before the first write, and a
failure after a write takes the written paths back out. The selected versions are
recorded in `org.agent-vm.version.node` and `org.agent-vm.version.gh`, and the gate
refuses a label that disagrees with its pin.

The ordering is observed, not assumed: the installer appends every fetch,
extraction, attestation and publication to `--events FILE` when a caller asks for
one, and `script/test/artifact-pins.sh` asserts from that log that a mismatch
fetches the archive once and never starts extraction. The same suite replays the
two regressions a reviewer introduced into the installer (extraction before the
digest check, and a second fetch after a mismatch) against a copy and requires the
log check to catch both.

What it does not prove, and this document does not claim: that a release is safe,
that the origin served the same bytes to another build (the committed hash is the
authority), or that the in-build `gh` verifier is trustworthy beyond its own
committed hash — the authoritative attestation check for the GitHub CLI is the
pin-time one recorded in the pin, because `gh` is the artifact it verifies. There
is no fallback to apt, npm, a mirror or `latest`: an unreachable or changed input
fails the build.

The Sigstore trusted root is pinned: `images/artifacts/gh-trusted-root.jsonl` is
committed, its SHA-256 is recorded in `images/artifacts/gh.json`, and each `gh
attestation verify` of the GitHub CLI artifact receives it through `--custom-trusted-root`. Verification is
offline and hermetic and never refreshes trust material over the network; a
missing, symlinked, malformed or mismatched root refuses before the archive is
fetched.

## Codex standalone payloads

Codex is a **committed payload closure**, not a release-artifact pin in the Node
and GitHub CLI sense. The decision and its rejected alternatives are in
[ADR 0009](adr/0009-codex-payload-pins.md); this section is the canonical policy.

| Selected | Committed identity | Authentication |
|---|---|---|
| `rust-v0.172.0` (`org.agent-vm.version.codex`, `ARG AGENT_VERSION_CODEX`) | `images/tools/codex/pin.json`: exact `linux/amd64` and `linux/arm64` package URLs plus SHA-256, the original exact-tag API metadata, the original `codex-package_SHA256SUMS`, and both original `.sigstore` bundles | pin-time `cosign verify-blob` (v2.4.1) under the exact workflow identity and OIDC issuer, with default certificate-chain, SCT and Rekor verification |

**Why this selection.** `rust-v0.172.0` is the newest stable release that had
been published for at least seven days at bump time (ADR 0018). Earlier bumps
stopped at `rust-v0.163.0` because `rust-v0.166.0` and later declare a
package-metadata key (`execServer`) the committed package policy did not accept.
That policy was reviewed and extended (ADR 0009, amendment below): the key must
name `bin/codex-exec-server`, the payload ships that file as a regular executable,
and the preflight requires it. The vendored installer snapshot is refreshed to the
selected release's `install.sh`; `install.patch` is regenerated against it (the
reviewed runnable behavior is unchanged), and the whole archive is extracted, so
the companion binary lands beside the entrypoint.

**Build ordering.** The hook derives the pin directory from the owning source
directory, runs the real offline `check` for the exact slot, and only then runs
the vendored installer. The vendor asks `select` for the four-field selection (no
`eval`), downloads exactly one URL once, re-hashes it against the committed
digest, runs `preflight` (bounded member policy, package metadata, ELF machine)
and only then extracts, links and reports. A pre-existing
`packages/standalone` root is refused before any probe, because an already
installed same-version executable could otherwise satisfy the version report and
skip the content check entirely.

**Single-URL egress.** A Codex build reaches exactly one endpoint: the committed
release's package for the architecture under test, on `github.com`, HTTPS/443,
`GET`, no query, plus the signed CDN redirect GitHub issues for it.
`script/test/shipped-installer-network.sh` allows nothing else, and a successful
run asserts from the request log that the tag API, the checksum manifest and any
Sigstore endpoint were never contacted.

The redirect target is learned only from the response to an already-allowed
request, and only its signed query is exempt from the shape rules: HTTPS, port
443, no credentials and a host in the config's `learn_hosts`
(`release-assets.githubusercontent.com`, `objects.githubusercontent.com`) are
still required, and deny patterns still apply to it. An allowed response that
points anywhere else is refused and logged rather than being parked in the
allowlist.

**No arbitrary versions.** An exact version that the pin does not select is a
refusal. There is no alternate Codex selection in
`script/test/fixtures/installer-egress/selections.tsv` (its alternate column is
`-`), and the maintenance tool never edits that file: a real bump requires a human
to update the fixture default after reviewing the proposal.

**Signature limits.** Ordinary builds prove committed bytes, not cryptographic
verification; they never contact Sigstore. Pin-time verification is the only
cryptographic step, it needs a maintainer host with `cosign v2.4.1` and network
access to Sigstore's production TUF root, and it fails closed. Cryptographic
verification is deliberately not implemented in `internal/codexpin` and cosign is
not an image input. No hash-only exception is used.

**Maintenance.** Only `script/dev/pin-codex.sh` writes the pin, its four evidence
files and the Codex ARG, and only through the shared publication transaction
(`internal/publication`, ADR 0017). Typical commands:

```bash
script/dev/pin-codex.sh --check
script/dev/pin-codex.sh --version rust-v0.172.0 --cosign /absolute/path/to/cosign
bash script/build/agent-versions.sh --check
bash script/build/agent-versions.sh --write --cosign /absolute/path/to/cosign
```

`--check` is offline: it re-hashes the committed evidence, validates the policy
and the single ARG/label, needs no payload archive and no cosign, and says it is
not a signature check. The write path additionally resolves both payloads, both
bundles and the original metadata, verifies both with the real verifier, preflights
both archives and publishes the six files as one transaction. A same-release
payload, manifest or security-projection change is refused rather than re-pinned.
Statuses are the shared ones: `0` published or unchanged, `1` failed with the
sources unchanged or fully restored, `2` usage, `3` undecided/incomplete recovery
with every retained directory printed, `128+N` after a signal whose rollback
restored the sources (the six signal windows and what each retains: the
`internal/publication` package header).

The suite that holds this tool to its answers is
`go test ./script/test/pinsuite/codex`. Its fixture builders are also commands,
`script/dev/avm-test.sh write-fixture --tool codex --dir /abs/DIR [--version
rust-v0.172.0]` and `write-installer-fixture --tool codex --dir /abs/DIR
--release rust-v0.172.0 --target TRIPLE --native-script /abs/FILE
[--package-version V] [--package-target TRIPLE]`: a synthetic committed-shape
closure, and the closure plus the six upstream documents, the selected archive and
the served tree that `script/test/codex-installer.sh`,
`go test ./script/test/pinsuite/agentversions` and `script/test/vendored-installers.sh` mount.
Both are the same builders the cases call. Every path must be absolute: the
wrapper runs from the checkout, so a relative path would name a different tree
than it did for the caller.

## The agy hash-only artifact

The Antigravity CLI is a release artifact with **no upstream signature at all**.
The decision, its rejected alternatives and its stop condition are in
[ADR 0012](adr/0012-agy-hash-only-artifact-pin.md); this section is the canonical
policy.

| Selected | Committed identity | Authentication |
|---|---|---|
| `1.4.11` (`org.agent-vm.version.agy`, `ARG AGENT_VERSION_AGY`) | `images/tools/agy/pin.json`: exact `linux/amd64` and `linux/arm64` release URLs plus SHA-256 **and** SHA-512, the `release.json` GitHub metadata and the two per-architecture updater manifests, all four committed by SHA-256 | `hash-only`: at pin time the downloaded bytes had to equal both GitHub's asset `digest` and the manifest's `sha512`, and the build re-checks the committed records before it fetches. Integrity is cryptographic (SHA-256/SHA-512); publisher authentication is not — no signature, attestation or independent identity is verified |

`hash-only` is a named authentication kind in the shared model and is bound to
the artifact name: `agy` accepts it, Node and the GitHub CLI still refuse it.
The pin is **not** a base input — `images/tools/agy/`, unlike
`images/artifacts/`, is not covered by `images/base-inputs.sha256` — because it
records an agent selection that the standard recipe owns.

**Build ordering.** `install-agy.sh` reads the committed version, refuses any
`AGENT_VM_VERSION_AGY` the pin does not select, and only then runs the shared
installer, which re-hashes and re-parses the committed corroboration evidence
against the pin *before* it fetches anything. A hand-edited evidence file, a
manifest naming another version, or a release whose digest disagrees with the pin
is a refusal with zero requests made. Then: exactly one download of the computed
release URL, SHA-256 (and the committed SHA-512) compared, archive preflighted
(exactly one regular executable member `antigravity`, within the per-artifact
ceilings), ELF machine checked for the pin's architecture, and published as
`/usr/local/bin/agy` and nothing else. The image sets
`AGY_CLI_DISABLE_AUTO_UPDATE=1` because the binary would otherwise replace the
reviewed bytes in a guest.

**Single-URL egress.** An `agy` build reaches exactly one endpoint: the committed
release's asset for the architecture under test, on `github.com`, HTTPS/443, `GET`,
no query, plus the signed CDN redirect GitHub issues for it.
`script/test/shipped-installer-network.sh` denies the tag API, the manifest host,
GCS, `latest` paths, the musl asset and every adjacent version.

**No arbitrary versions.** A version the pin does not select is refused, and the
alternate column for `agy` in
`script/test/fixtures/installer-egress/selections.tsv` is `-`. The maintenance
tool can only pin the release Google's manifest currently names: an older
`--version` is refused rather than fetched, and a same-release upstream rewrite is
refused rather than re-pinned. A real bump therefore needs a human to update the
`selections.tsv` default after reviewing the proposal.

**Maintenance.** Only `avm-pin agy` — through `script/dev/pin-agy.sh` — writes the
pin, its three evidence files and the agy ARG, and only through the shared
publication transaction (ADR 0017). Typical commands:

```bash
bash script/dev/pin-agy.sh --check
bash script/dev/pin-agy.sh --version 1.4.11
bash script/build/agent-versions.sh --check
bash script/build/agent-versions.sh --write --cosign /absolute/path/to/cosign
```

The suite that holds this tool to its answers is `go test
./script/test/pinsuite/agy`; `script/dev/avm-test.sh write-fixture --tool agy
--dir /abs/DIR` builds the release fixtures it and `go test ./script/test/pinsuite/agentversions`
share, by publishing through the real writer.

`--check` is offline: it re-hashes the committed evidence, requires it to agree
with the pin and the single ARG/label, and says it is not a fresh corroboration.
The write path downloads the manifests, the release metadata and both archives,
corroborates each archive against both channels, preflights both archives and
publishes the five files as one transaction. Statuses are the shared ones: `0`
published or unchanged, `1` failed with the sources unchanged or fully restored,
`2` usage, `3` undecided/incomplete recovery with every retained directory
printed, `128+N` after a signal whose rollback restored the sources (the six
  signal windows and what each retains: the `internal/publication` package
  header).
`script/build/agent-versions.sh --write` resolves the manifest and delegates to
this tool **before** the Codex transaction, so a manifest that moves mid-run
leaves every file untouched.

## Claude native payload

Claude Code is a **committed payload closure** whose native installer runs offline.
The decision, the measured native-installer behaviour and the rejected
alternatives are in [ADR 0013](adr/0013-claude-native-payload-pin.md); this
section is the canonical policy.

| Selected | Committed identity | Authentication |
|---|---|---|
| `2.1.319` (`org.agent-vm.version.claude`, `ARG AGENT_VERSION_CLAUDE`) | `images/tools/claude/pin.json`: the signed upstream `manifest.json` and its detached `manifest.json.sig` as committed evidence, the hand-committed release key, and for `linux/amd64` / `linux/arm64` the exact executable URL, SHA-256 and byte size | upstream OpenPGP: the detached signature over the committed manifest is verified with the committed release key, and the pin's fingerprint must be that key's single primary and the signature's `VALIDSIG` primary |

**Build ordering.** `install-claude.sh` requires the committed closure, refuses an
exact-but-unpinned version before the vendored installer runs, and exports the pin
directory. The vendored installer refuses a non-fresh layout, takes `URL SHA256
SIZE` from `recipe-contract claude-pin select` (which re-hashes every evidence file, verifies
the signature and requires the signed manifest's version, binary, checksum and
size to equal the pin), makes exactly one classified download, checks its SHA-256
and size and the ELF machine of the manifest token, and only then places the bytes
at `$HOME/.local/share/claude/versions/<v>` with an absolute launcher symlink.
Bytes that agree with the pin, the manifest and the signature but are not the
expected ELF are refused and removed before placement.

**Offline native step.** Anthropic's `claude install` has a hardcoded CDN base and
re-downloads a secondary payload that no hook can verify before use. The verified
payload is therefore pre-placed in the layout the native installer expects, and
the native step runs in its own `RUN --network=none`: `setup-claude.sh`
re-verifies the placed bytes, layout and mode before executing anything, runs
exactly `"<versions>/<v>" install "<v>"` under `timeout --kill-after=5 300` with
the notifier suppressed, and re-verifies the payload and the native state
afterwards. A future release that insists on downloading fails the build. A
failure after placement is exit 1 — hard in every soft-fail mode — and the
soft-fail cleanup still names only its two original targets, never `versions/`.

**Background auto-update disabled.** The image sets `ENV DISABLE_AUTOUPDATER=1`.
`verify-claude.sh` requires that value in the build environment and checks that
the installed payload still contains the name `DISABLE_AUTOUPDATER`, and the
standard image runtime audit checks that a container started from the finished
image has it. The native layout keeps
`installMethod: native` and `autoUpdates: false` in `/opt/agent/.claude.json` for
the native-state gate. The cause, the limited scope of the switch (an explicit
`claude update` still runs) and its plugin auto-update side effect are in
[ADR 0013](adr/0013-claude-native-payload-pin.md).

**Single-URL egress, no route learning.** A Claude build reaches exactly one
endpoint: `https://downloads.claude.ai/claude-code-releases/<v>/<token>/claude`,
HTTPS/443, `GET`, no query. The gate sets `https_only`, `deny_redirects`,
`learn_redirects: false` and no `learn_hosts`, because `downloads.claude.ai`
answers the asset directly and any redirect would be a route change to review. The
gate runs the offline setup step through the proxy as well, so a native request is
a logged `DENY`, and a real-network control (the launcher removed) requires that
denial. If the control produces no `DENY`, acceptance stops rather than the
assertion being weakened. Maintenance is deliberately different: every *initial*
request goes to `downloads.claude.ai`, and the shared owner transport may follow
a redirect only to `release-assets.githubusercontent.com` or
`objects.githubusercontent.com`; the bytes are verified regardless, so the
serving host cannot change what is adopted
([ADR 0013 § Egress](adr/0013-claude-native-payload-pin.md)).

**Signature policy.** The build binds the pin's fingerprint to the committed key
file's single primary and to the signature's `VALIDSIG` primary; it does not
compare that fingerprint with a code constant. `script/dev/pin-claude.sh`
(write mode and `--check`) and the Rust source gate hold the pin to the reviewed
fingerprint `31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE`. A signature made by a
reviewed signing subkey is accepted; a pin or key file naming a subkey is refused,
and so is a key file carrying secret key material (`sec`/`ssb`), which a
single-primary count of `pub` records would otherwise let past.
There is no hash-only exception. `manifest.json.raw-sig.json` is not verified and
not used: it is an RSA record over an undocumented payload that does not verify
over the manifest bytes under any tried canonicalization.

**No arbitrary versions.** An exact version the pin does not select is refused,
and the alternate column for `claude` in
`script/test/fixtures/installer-egress/selections.tsv` is `-`.

**Maintenance.** Only `script/dev/pin-claude.sh` writes the pin, both evidence
files and the Claude ARG, and only through the shared publication transaction
(`internal/publication`), after printing a field-by-field payload delta. Typical
commands:

```bash
script/dev/pin-claude.sh --check
script/dev/pin-claude.sh --version 2.1.319
bash script/build/agent-versions.sh --check
bash script/build/agent-versions.sh --write --cosign /absolute/path/to/cosign
bash script/test/shipped-installer-network.sh agent-vm-base:local --platform linux/arm64 --tool claude
```

The suite that holds this closure to its answers is
`go test ./script/test/pinsuite/claude`; `bash script/dev/avm-test.sh write-fixture
--tool claude --dir /abs/DIR --signer /abs/DIR` builds the closure fixtures it and
`go test ./script/test/pinsuite/agentversions` share, signed by the throwaway key in `--signer`.

`--check` is offline: it re-hashes the committed evidence, verifies the signature,
requires the reviewed signer and the single ARG/label, and says it is not a fresh
fetch. The write path requires the published key to be byte-identical to the
committed one and the committed key's primary to be the reviewed signer, verifies
the signature, requires both downloaded executables to match the signed manifest
and to be ELF objects for their machines, and refuses a same-release rewrite. It
never writes the key. Statuses are the shared ones: `0` published or unchanged,
`1` failed with the sources unchanged or fully restored, `2` usage, `3`
undecided/incomplete recovery with every retained directory printed, `128+N` after
a signal whose rollback restored the sources (the six signal windows and what each
retains: the `internal/publication` package header).
`script/build/agent-versions.sh --write` runs it after agy and before Codex,
because Codex stages from the Dockerfile Claude has already published and refuses
a staged Claude ARG difference. Key rotation is manual:
[CONTRIBUTING § Claude native payload pin](../CONTRIBUTING.md#claude-native-payload-pin).

## The Rust example's toolchain closure

`examples/layers/rust-dev` is a *checked-in example*, so its Rust inputs are in
scope: the example commits a reviewed finite closure and rustup installs only
from it. The record is
[`rust-toolchain/pin.json`](../examples/layers/rust-dev/data/rust-toolchain/pin.json)
and the decision is [ADR 0007](adr/0007-rust-example-toolchain-pins.md).

What the closure contains, for `linux/amd64` and `linux/arm64`: the exact
`rustup-init` (1.28.2) SHA-256 per host with its original upstream `.sha256`
sidecar; the original signed `channel-rust-<version>.toml` with its `.sha256` and
detached `.asc`, plus Rust's release key; and the SHA-256 and detached OpenPGP
signature of each selected archive — `rustc`, `cargo`, `rust-std`,
`clippy-preview`, `rustfmt-preview` for the GNU host and `rust-std` for the
matching musl target.

What an ordinary build proves: every committed evidence digest matches; the
manifest's `.sha256` line and detached signature verify against the committed key
and primary fingerprint; the manifest's release date, version, profile, renames
and each selected `xz_url`/`xz_hash` agree with the pin; the selection is exactly
what rustup 1.28.2 derives for this host — the minimal profile's entries looked
up in the host's *merged* component table (rustup appends `extensions` to
`components` with `is_extension = true` and searches the result), keeping each
found row's own host or `*` target, plus the renamed explicit clippy/rustfmt
components and the explicitly requested musl standard library, deduplicated by
package and target — and it must equal the committed six (a changed profile,
rename, removed/retargeted component or extension, an added host extension, a
target-independent selection such as a coherent wildcard `rust-mingw`, or added
required host component stops for review); the exact key set of every pin object and of each
selected manifest entry is fixed, so unknown or renamed fields stop for review;
the selected entry advertises a full xz pair, **no** zstd fields and no gzip
half-pair
(rustup 1.28.2 prefers zstd, so a zstd pair would bypass the pinned hash); the
bootstrap's ELF machine matches the host; each archive's detached signature
verifies before its members are inspected; the decompressed stream is counted so
a small archive cannot expand past its bound through padding or GNU/PAX extended
headers; every member is canonical, inside the single expected prefix, has a
directory (never a file or link) as every ancestor, is free of duplicates,
devices, fifos and setuid/setgid on any member kind, and the top-level entry is
counted like any other member; the rust-installer version-3 metadata names
exactly the expected component, uses only canonical `file:`/`dir:` directives,
and covers every payload leaf; the expected
executables are ELF binaries for the selected architecture, and the rust-std
archive carries the selected target's standard library. Only then does the
committed `rustup-init` execute, against an invocation-private `file://` layout
holding the original manifest bytes and only the verified archives. There is no
fallback origin, no re-resolution and no checksum refresh.

The exception: `rustup-init` publishes a `.sha256` sidecar but no detached
signature, attestation or release object for 1.28.2, so its use is recorded as a
**scoped, dated, per-architecture hash-only exception** in `pin.json` — exact
versioned URL and digest per host, the upstream `.sha256` and installation-doc
evidence, the reviewer, and a reassessment condition. It is not a claim that the
bootstrap publisher is authenticated, and a nearby unsigned checksum is only a
cross-check. The signed toolchain archives are verified and therefore need no
exception. Changes to a hash-only exception need human review: the writer prints
`hash-only bootstrap exception requires renewed review`, shows the old and new
identity, and publishes nothing until a reviewer re-dates it.

## The Go example's gopls closure

`examples/layers/go-dev` is a checked-in example, so its gopls input is in scope.
The example no longer runs `go install golang.org/x/tools/gopls@VERSION`, which
let the `go` command choose the module graph and accept sums it obtained during
the build. It commits the whole selection instead: the record is
[`gopls-closure/pin.json`](../examples/layers/go-dev/data/gopls-closure/pin.json) and
the decision is [ADR 0008](adr/0008-go-example-gopls-closure.md).

What is committed: a tiny wrapper Go module (`tool golang.org/x/tools/gopls` plus
every selected module as an indirect requirement), the full tidy `go.sum` with
both checksum kinds, the root module's own upstream `go.mod` bytes, a
length-framed `THIRD_PARTY_LICENSES` transport of the reviewed notice files, and
`pin.json` binding all four by digest together with the reviewed scope
(root, `go.mod`, `go.sum`), the reviewer and date, the unauthenticated proxy
provenance and the partial VCS signature inventory. For v0.23.0 that is 23
modules, 34 zip `h1` lines, 101 `/go.mod` lines and 38 notice files.

What an ordinary build proves (the layer's own `install` verb, driven by
`install-gopls.sh`): the committed bytes match their digests; the wrapper is in
its reviewed canonical form; `go.sum` carries both checksum kinds for every
selected module; the root `go.mod` evidence matches its `h1`; every selected
module is named by the root's own `go.mod` at the same version (the reviewed
current-pin adoption restriction); the build runs with `-mod=readonly` in an
environment the helper constructs — `GOTOOLCHAIN=local`, no inherited
`GOFLAGS`/`GOPROXY`/`GONOSUMDB`/`GOENV`/`GOWORK`, private caches, `CGO_ENABLED=0`,
`GOOS=linux` and the image's `GOARCH`; and the resulting binary's own build info
reports the pinned compiler, the pinned target and exactly the reviewed modules
with exactly their sums, after which the licence file is published from the same
verified bytes. The `GoCommand` set is closed, so `go get`, `go install`,
`go mod tidy|download|vendor` are not expressible in an ordinary build.

The recipe additionally re-reads the same five files offline with the layer's own
Go reader (`go-dev-helper check`, `#249`), which runs no Go command and makes no
network request: the same rules as the paragraph above, in one implementation. Its
differences from the Python reader #254 deleted are the reproduced `#188` G3 defects,
each declared by name in `script/test/pinsuite/goplsclosure`.

What it does not prove: that the release is safe, that the publisher authorised
its bytes, or that the transported notices are legally sufficient. It also does
not cover a guest's own `go get`, `go install` or project module download — those
are user/project actions outside the guarantee. `GOTOOLCHAIN=local` bounds the
toolchain half of that: a module asking for a newer toolchain fails locally
rather than downloading one.

Determination: for this closure the reviewed authentication channel for module
content is sum.golang.org under the explicit verifier key plus the committed
`go.sum`; the log establishes consistency, not publisher approval. VCS release
signatures available for three selected modules are inventoried but neither
verified nor used as module authentication, and the trusted-identity / zip-binding
policy is [still owned elsewhere](#work-still-owned-elsewhere). A change to the
root, sums, notice layout, signature inventory or policy requires a renewed
**dated, scoped module-channel determination**: the writer prints
`module-channel determination requires renewed review` and publishes nothing.

The four retained archive SHA-256 values (`GO_AMD64_SHA256`, `GO_ARM64_SHA256`,
`GOLANGCI_LINT_AMD64_SHA256`, `GOLANGCI_LINT_ARM64_SHA256`) and both archive
installers are unchanged by this closure; each native run records their
`sha256sum -c` OK lines. Hash checks are not signature verification — see
the follow-up below.

Maintenance:

```sh
bash script/dev/upgrade-gopls.sh v0.23.0 --review-determination YYYY-MM-DD --reviewer NAME
bash script/dev/upgrade-gopls.sh --check          # offline verification only
```

## The Roc example's release archive

`examples/layers/roc-dev` pins one third-party release with plain recipe `ARG`s,
as `go-dev` pins its Go and golangci-lint archives: `ARG ROC_VERSION` and the
per-architecture `ROC_AMD64_SHA256`/`ROC_ARM64_SHA256`. Its bind-mounted
`install-roc.sh` refuses a version that is not a three-number release tag and a
digest that is not one lowercase SHA-256, runs `sha256sum --strict -c` on the
downloaded tarball before it extracts anything, and requires the archive's
entries to be exactly the release directory and three regular files
(`script/test/example-layers.sh` holds the check-before-extract order as a text
guard; `script/test/pinsuite/layerbuild` runs the installer against a fake
download and requires the refusals). There is no pin file, writer or helper.

The digests are the build's only authentication. Roc's release is immutable on
GitHub and carries a GitHub release attestation over every asset's SHA-256; the
maintainer moves the pin by hand with the
[bump procedure](../examples/layers/README.md#bumping-the-roc-pin), which prints
the new `ARG` values only after `gh release verify-asset` accepted both tarballs
and both listed cleanly as the reviewed layout. A build cannot check the
attestation itself: the check needs the network and a token, and the
attestation's certificate is GitHub's release attester rather than an Actions
workflow, so `gh attestation verify --bundle` refuses it offline. This is not the `hash-only`
kind of [ADR 0012](adr/0012-agy-hash-only-artifact-pin.md), which names a
committed pin record whose upstream publishes nothing verifiable: nothing here is
recorded under `images/artifacts/` or in a pin file, and the recipe's only
inventory entry is its parent in `images/parent-pins.json` `recipes`.

## Repository base identity: a committed input manifest

The external pins above bound *parents*. A local base is a source input to the
standard image and to a copied extension, and the tag `agent-vm-base:local` can
point at a base built from any checkout. The committed manifest binds that local
edge to reviewed source bytes:

```
reviewed external pin ──Docker digest check──► base
tracked base files ─────host generator───────► images/base-inputs.sha256
                                                  │ sha256sum -c in base and standard
                                                  └─ manifest hash ──► parent stamp == consumer expectation
```

- [`images/base-inputs.sha256`](../images/base-inputs.sha256) lists every
  git-tracked file under the fixed roots `.dockerignore Dockerfile apt-policy
  artifacts install-artifact.sh install-build-ca.sh install-pnpm.sh
  install-zellij.sh pnpm recipe-contract verify-base-inputs.sh` — one
  `<64-hex>  <images-relative path>` line per file,
  byte-sorted, no header and no self entry. New files must be `git add`ed before
  they can be listed. The **identity** is `sha256:` plus the SHA-256 of the
  manifest bytes.
- `script/build/base-inputs.sh` (over `avm-pin base-inputs`) is the only writer: `inputs`, `--check`,
  `--write` and an internal `--stage TREE OUT`. No image build can regenerate it.
  `--check` and `--write` hash the *worktree* under `images/` on purpose, so they
  publish exactly the bytes a local build would read; the tracked set still comes
  from the git index. Only `--stage`, which the parent-pin refresh uses, reads a
  tree the caller assembled and therefore isolates the identity from local edits.
- The base's **last** RUN re-hashes exactly the listed entries
  (`images/verify-base-inputs.sh`) and stamps the manifest hash at
  `/opt/agent-vm/base/source-identity`.
- The standard recipe's **first** product RUN re-hashes the same entries with an
  identical mount list and compares the inherited stamp, so a base from other
  sources fails before any agent installation.
- `examples/base-extension/Dockerfile` carries the generated default
  `AGENT_VM_BASE_IDENTITY` and compares it with the inherited stamp.
  `--build-arg AGENT_VM_BASE_IDENTITY=<identity>` is an explicit acceptance of
  another base, not authentication of it, and a copied extension keeps the
  default of the checkout it came from.

Limits, in addition to [what the guarantee is and is not](#what-this-guarantee-is-and-is-not):

- **Source identity, not byte identity.** Two builds of these sources can still
  differ: apt state and caches, platform, build arguments, Zellij overrides and a
  persisted build CA are outside the identity. Such bases and their descendants
  pass; a consumer that needs exact bytes must select and trust an immutable
  image ID separately.
- **Untracked content is outside it.** `sha256sum -c` checks listed entries and
  never walks the mount, so an untracked file that a directory `COPY` or mount
  happens to include is not described. Whether the list is *complete* is a
  host/CI question (`--check` compares the rendered manifest with the committed
  one; a build never discovers a missing entry), not something a single build can
  answer.
- **No protection against a forged stamp.** The daemon store and the inherited
  stamp are trusted, a stale stamp cannot attest later modifications, and an
  externally supplied host-helper context stays outside the identity.
- **`docker build -f OTHER` is outside it.** The identity covers the normal
  `-f images/Dockerfile` path, where the mounted Dockerfile is the recipe used.

A listed input that changed without regeneration fails with
`base-inputs: inputs/default drift; run: bash script/build/base-inputs.sh --write`
(the host gate names the differing files). A consumer that inherits a base
without a stamp fails with `base-inputs: BASE_IMAGE has no repository base
identity; rebuild the base from this checkout`, and a stale one with
`base-inputs: BASE_IMAGE declares <stamp>; this checkout expects <identity>;
rebuild the base`. The extension says `use --build-arg AGENT_VM_BASE_IDENTITY=<stamp>
only if you intend that base` instead. Editing a listed input requires:

```bash
bash script/build/base-inputs.sh --check   # green before you start
# edit images/… (or add a file and `git add` it)
bash script/build/base-inputs.sh --write   # manifest + extension default, one transaction
git add images/base-inputs.sha256 examples/base-extension/Dockerfile
bash images/build.sh base && bash images/build.sh standard
```

`--write` publishes both files transactionally: `0` published or unchanged, `1`
failed with the sources unchanged or fully restored, `2` usage, `3` undecided or
incomplete recovery — the work directory is retained and printed, its numbered
backups are `0` for the manifest and `1` for the extension, and you recover them
before any further edit, build or commit. It is never automatic: a build verifies
the committed bytes and nothing else. It needs GNU coreutils `sha256sum`; without
it the generator refuses with `1` and names the missing tool.

## Build CA: verified content, refused in public releases

A host CA supplied as a build secret is persisted trust material, so it is
installed only together with the SHA-256 of the certificate a reviewer chose:
`BUILD_CA_SHA256`, as described in
[optional build trust](../README.md#optional-build-trust).
`images/install-build-ca.sh` refuses a missing or malformed hash, a hash that
does not match the secret, anything other than exactly one PEM certificate, and
a secret that does not parse as X.509; all structure and hash checks run before
apt or any trust write. The successful path installs the certificate and records
`sha256:<hash>` at `/opt/agent-vm/base/build-ca-sha256` and in the
`org.agent-vm.build-ca.sha256` label; a build without a CA records `none`.
`script/release/build-standard.sh` (`avm-release build`) inspects that label after the base build and refuses to
continue when it is missing or nonempty, and `avm-release`
refuses `--label org.agent-vm.build-ca.sha256=...` on a public build, so a
published standard image is never built through the build-CA interface of this
repository. `CA_SHIM_CACHEBUST` is removed; the declared
tombstone argument exists only to reject it.

What that does not cover: the refusal is a read of one label plus a command-line
check, not an inspection of image content. A base built by other means, or
labelled by other tooling, is outside it; `images/standard/Dockerfile` is not
inspected at all, so a certificate installed by an edited standard recipe would
be a reviewed source change rather than something this gate can detect.

The hash is a build cache key, the secret bytes are not: a changed hash reruns
the verification, changed bytes under an unchanged hash may reuse a previous
valid layer, and a mismatch proof needs `--no-cache`. A build CA does not make
the image reproducible or authenticated; the image ID stays outside this
policy's identity.

## Reviewed hash-only exceptions

The two Docker Official Image parents carry a dated, digest-bound exception
instead of an upstream signature:

- **Why:** Docker Content Trust, the channel that signed official images, is
  retired and its DOI certificates expire. Docker points base-image consumers at
  signed Docker Hardened Images, and no supported replacement signing scheme is
  published for these two images as of the recorded date. Unsigned in-index
  attestation manifests are metadata, not authenticated provenance.
- **What is reviewed instead:** the registry digest, the per-platform source
  revision and creation time, and (for Go) the build-fragment directory that must
  match the selected tag. Evidence URLs and a reassessment condition are recorded
  in the inventory itself.
- **Reviewed on:** see `verification.reviewed_on` per pin. A refresh that changes
  a digest prints `hash-only exception requires renewed review` and must be
  re-dated by a reviewer before merge. The resolver never rewrites the
  rationale, its evidence or the review date: on a changed digest it keeps all
  three exactly as reviewed, advances only `resolved_on`, and leaves the
  now-stale `reviewed_on` in place so a human has to bump it deliberately.
- **Stop condition:** if a supported verifiable signing scheme is published for
  either image, refresh stops until a verifier and a policy update exist.

The Rust example's `rustup-init` bootstrap is a third instance, scoped to that
example: its record lives in the example's `pin.json`
([details above](#the-rust-examples-toolchain-closure)) and it is re-reviewed on
every bootstrap identity change or newly published signing/attestation scheme.

`agy` (the standard image's seventh agent) is a fourth instance, and the only
one inside a maintained runtime image: Google publishes no signature, attestation
or immutable release for the Antigravity CLI, so the pin is `hash-only` and is
corroborated only by GitHub's asset digest plus Google's updater manifest. The
rationale, the two-channel argument, the reassessment condition and the accepted
risk are in [ADR 0012](adr/0012-agy-hash-only-artifact-pin.md) and the
[agy hash-only artifact](#the-agy-hash-only-artifact) section above. It is
re-reviewed whenever the upstream distribution gains anything verifiable, and it
is never treated as a precedent for a lower bar on an artifact that could be
signed.

The Go example's closure is a different kind of record: it is a **dated, scoped
module-channel determination**, not an absence-of-signatures exception. It states
which channel authenticated the module content (sum.golang.org under the explicit
verifier key plus the committed `go.sum`) and that the log proves consistency
rather than publisher authorisation; the available VCS signatures of three
selected modules are inventoried there as evidence, unverified and unused. It is
renewed on a change of root, sums, notice layout, signing inventory, rationale or
verifier key ([details above](#the-go-examples-gopls-closure)). A missing
signature is therefore neither claimed nor excused here: the per-module signer
policy is outstanding work, below.

The released standard image is a different case: it must authenticate. Its pin
carries GitHub attestation provenance with repository `gregwebs/agent-vm-images`,
the composed signer workflow `.github/workflows/release-standard.yml`, source ref
`refs/heads/main`, hosted-runner refusal, no token, and both the metadata and
index bundles. A missing signature is a hard failure; there is no hash-only
fallback for it.

## Maintenance: refreshing a pinned release artifact

Only `script/dev/pin-artifact.sh` writes `images/artifacts/*.json`, their evidence
files and the `org.agent-vm.version.<name>` labels, on a maintainer host. It is the
`artifact` subcommand of the Go `avm-pin` binary, compiled on first use (ADR 0017).
Codex is *not* one of those artifacts: its closure has its own writer and policy
([Codex standalone payloads](#codex-standalone-payloads)).

```bash
script/dev/pin-artifact.sh --artifact node --version 22.23.5
script/dev/pin-artifact.sh --artifact gh --version 2.104.0
script/dev/pin-artifact.sh --check      # re-verify what is committed
```

It resolves that exact `X.Y.Z` for `linux/amd64` and `linux/arm64`, verifies every
piece of evidence (Node: the signature against `--key`, default the committed
release key; GitHub CLI: validates the committed trusted root, then runs `gh
attestation download` plus `gh attestation verify` with the pinned policy and
`--custom-trusted-root`, using the maintainer's `gh` login for the download), and
only then publishes the pin, the bundles and the label as one transaction. Statuses match
the other maintenance tools: `0` published or unchanged, `1` failed with the
sources unchanged or fully restored, `2` usage, `3` undecided or incomplete
recovery (the work directory is retained and printed). It refuses
`GITHUB_ACTIONS=true`, refuses a version that is not exactly `X.Y.Z`, never
adopts a newer release by itself and never commits. A successful run prints the
follow-up step, because the pin is a base input:

```bash
bash script/build/base-inputs.sh --write
git add images/artifacts images/Dockerfile images/base-inputs.sha256 \
    examples/base-extension/Dockerfile
bash script/test/artifact-pins.sh && go test ./script/test/pinsuite/...
bash script/test/node-toolchain.sh agent-vm-base:local --platform linux/arm64  # after a native rebuild
```

A Node key rotation is the same command with `--key new-key.asc`: the new key's
fingerprint becomes part of the reviewed pin, and a manifest signed by any other
key is refused.

## Maintenance: refreshing a parent

Only `script/dev/refresh-parent-pins.sh` writes these pins, on a maintainer host,
never in CI and never during a build:

```bash
bash script/dev/refresh-parent-pins.sh debian
bash script/dev/refresh-parent-pins.sh golang-builder
bash script/dev/refresh-parent-pins.sh standard-release X.Y.Z
```

Prerequisites on that host: Go (the wrapper builds `avm-pin`), Docker with a
reachable Linux daemon and buildx, `git`, GNU coreutils (`sha256sum`), `diff`,
`jq`, and `gh` with `attestation verify` (tested 2.97.0). `gh` needs no login —
parent attestations are verified anonymously.

It resolves against the live registries, authenticates the release metadata,
stages complete candidate copies, prints the proposal (old/new references,
per-platform digests, revisions, sources, verification method and the apt policy
diff) and then publishes every destination as one transaction.

Statuses match the other maintenance tools: `0` published or unchanged, `1`
failed with the sources unchanged or fully restored, `2` usage, `3` undecided or
incomplete rollback — the scratch directory is retained and printed, and
`recovery.json` beside the numbered backups lists every destination, whether it
existed and which backup restores it. Recover those destinations before further
edits, builds or commits. A rerun of an identical resolution prints `unchanged`
and rewrites no dates.

Safety properties: the destination list is computed by the tool and the publisher
refuses any staged path outside it; it refuses dirty, staged or untracked
*destinations*, symlinked or non-directory destination ancestors, a dirty or
staged **tracked** file under a base-input root, and any checked input that
changes while resolution runs. Only tracked files are enumerated, so an untracked
file elsewhere in the checkout neither blocks a refresh nor is covered by this
check. It never deletes a path it did not back up or create.

A refresh also republishes `images/base-inputs.sha256` and the extension
default, because a moved local parent changes a listed input. Review those two
files with the diff; the inventory itself is metadata the base does not consume
and is deliberately not listed.

Then review the diff, run the gates and rebuild both products:

```bash
git diff -- images examples
go test ./script/test/pinsuite/parentpins
go test ./script/test/pinsuite/baseinputs
bash script/test/contracts.sh
bash images/build.sh base && bash images/build.sh standard
bash script/test/parent-identity.sh agent-vm-base:local --platform linux/arm64
```

`golang-builder` takes no selection: the refresher resolves
`golang:<root go.mod toolchain>-trixie`, and `script/test/example-layers.sh`
fails when the example layer's builder `FROM` is not that tag at the recorded
digest. A Go toolchain change is a coordinated change of `go.mod`, this
inventory and the recipes, not a side effect of a refresh. Changing the
Debian release in `internal/parentpins/model.go` is likewise a reviewed source
change.

## Work still owned elsewhere

- ["Verify retained archive signatures and per-module VCS identities"
  #115](https://github.com/gregwebs/agent-vm-images/issues/115), a #94
  sub-issue: the Go toolchain `.asc`, the golangci-lint release attestations and a
  per-module VCS trusted-signer → module-zip binding policy. Under the owner's
  [amendment on #103](https://github.com/gregwebs/agent-vm-images/issues/103#issuecomment-6422547991)
  the gopls closure delivers AC3 closure-scoped only; the retained archive hashes
  (AC2) do not cover or excuse that remaining work.
- ["Repair the maintained-helper inventory in the image-source gate"
  #116](https://github.com/gregwebs/agent-vm-images/issues/116): the
gate's `maintained_helper_sources()` currently yields no entries, so a green
`cargo test` does **not** exercise helper-marker scanning. Do not cite that gate
as helper coverage, for the gopls closure helper or anything else, until #116
lands; this change is assured by explicit recipe checks, the helper's own
schema/environment tests, real-Go sandbox suites and manual security review.
- [#101](https://github.com/gregwebs/agent-vm-images/issues/101) owns optional
  Claude plugin inputs.
- The local edge is closed by the committed base-input manifest and the parent
  stamp described [above](#repository-base-identity-a-committed-input-manifest);
  it adds no new input owner. Broader all-input reconciliation is
  [#106](https://github.com/gregwebs/agent-vm-images/issues/106)'s.
