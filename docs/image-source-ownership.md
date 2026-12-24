# Image source ownership

This repository is the canonical maintenance owner of the base and standard
image sources, effective with this migration. Legacy base and standard copies
in agent-vm were frozen migration material until
[#265](https://github.com/gregwebs/agent-vm/issues/265) removed them and added
contributor-facing source integration. Do not synchronize
changes back or maintain two source owners. Example image definitions under
`examples/layers/` are owned here too; the copy agent-vm still holds is frozen
until [agent-vm #293](https://github.com/gregwebs/agent-vm/issues/293) deletes it
(see [Example images](#example-images-exampleslayers)).

## Provenance

Selective transfer from agent-vm commit
[`3ec78eebb7bdf743c93942a6ed2e5510de15c52d`](https://github.com/gregwebs/agent-vm/tree/3ec78eebb7bdf743c93942a6ed2e5510de15c52d).
Only committed files were read. Manifests, locks, runnable vendor installers,
upstream snapshots, patches, license/notice files and runtime payloads retain
the reviewed bytes and pins. Private npm metadata names containing “layer” are
historical names, not separate image products.

[Slice #263](https://github.com/gregwebs/agent-vm/issues/263) implements the source
boundary of [parent #257](https://github.com/gregwebs/agent-vm/issues/257) and its
own native source/audit/strict-egress gates passed (see the
[#263 close-out](https://github.com/gregwebs/agent-vm/issues/263#issuecomment-6018677984);
that evidence belongs to #263, not to a publication run).
[Publication #264](https://github.com/gregwebs/agent-vm/issues/264) adds a
maintained, image-owned standard release contract (one
`ghcr.io/gregwebs/agent-vm-standard` product, independent image versions,
digest-addressed OCI index plus archive/SBOM assets), described in
[standard image releases](standard-image-releases.md). The base stays local-only;
there is still no per-tool artifact service or universal boot contract. The
launcher/submodule integration remains #265 and is not claimed here, and
container/fixture checks do not demonstrate microsandbox boot or authenticated
sessions.

## Parent pins (#95)

`images/parent-pins.json` owns the external parents of every maintained recipe:
the Debian base, the build-only Go helper compiler and the released standard
image, each with its digest, per-platform provenance and reviewed verification
method. `images/apt-policy/` records the reviewed Debian repository/key baseline
extracted from the pinned parent; `images/apt-policy/check-sources.sh` is the
build-time check of that baseline, and `images/parent-pins.json`
`apt_open_gaps` is a closed, empty record: [#96](https://github.com/gregwebs/agent-vm-images/issues/96)
removed both remaining third-party instructions, so no maintained recipe may add
one.
`images/install-build-ca.sh` owns the optional host build CA: it verifies the
reviewed `BUILD_CA_SHA256`, installs the certificate, and records the hash in
the image and in a label the public release refuses. The only writer
of the pins and the baseline is
`script/dev/refresh-parent-pins.sh` over `avm-pin refresh-parent-pins` (with the staging rules in `internal/parentpins`), which
refuses CI execution; builds and the isolated release entrypoints only read them.
`images/Dockerfile:20` and the four `examples/layers/*` `ARG BASE_IMAGE`
declarations must name the pinned references literally. Policy, exceptions and
statuses: [image input policy](image-input-policy.md).

The *local* edge has its own owners: `images/base-inputs.sha256` is the committed
manifest of the images/ sources the base is built from;
`script/build/base-inputs.sh` is its only writer (it also rewrites the
`AGENT_VM_BASE_IDENTITY` default in `examples/base-extension/Dockerfile`);
`images/verify-base-inputs.sh` is the in-build check that stamps the base and
compares a consumer's inherited stamp; and
`examples/base-extension/check-base-identity.sh` is the extension's check. A
parent refresh republishes the manifest and the default, since a moved local
parent changes a listed input. `images/parent-pins.json` is metadata the base
does not consume and is deliberately not listed. Decision and limits:
[ADR 0005](adr/0005-repository-base-identity.md).

## Third-party release artifacts (#96)

`images/artifacts/<name>.json` owns the reviewed selection of Node and the GitHub
CLI: the exact upstream archive per architecture with its SHA-256, the member
prefix, the declared payload and the authentication evidence (a committed Node
release key, or a Sigstore bundle per architecture). `images/install-artifact.sh`
runs the `install-artifact` subcommand of the host-compiled `recipe-contract`
helper (`internal/artifactinstall` over `internal/artifactpin`), which is the only
installer and the only reader of a pin in an image;
`script/dev/pin-artifact.sh` (the `avm-pin artifact` subcommand) is the only
writer, and it also owns the
`org.agent-vm.version.<name>` labels in `images/Dockerfile`. `artifacts/` and
`install-artifact.sh` are base inputs, so a pin refresh is followed by
`bash script/build/base-inputs.sh --write`. Decision, limits and evidence:
[ADR 0006](adr/0006-third-party-artifact-pins.md) and the
[image input policy](image-input-policy.md#pinned-third-party-release-artifacts).

## Agent payload closures (#97, #98, #131)

Three agent selections are content pins rather than version ARGs alone.

- **Codex** (`images/tools/codex/`): the pin, its four evidence files and the
  vendored installer. The reader is the image's own `recipe-contract codex-pin`
  (ADR 0017), so the pin directory carries reviewed bytes only;
  `script/dev/pin-codex.sh` is the only writer. See
  [ADR 0009](adr/0009-codex-payload-pins.md).
- **Claude** (`images/tools/claude/`): the pin, its two evidence files (the signed
  manifest and its detached signature), the **hand-committed** release key,
  the three hooks (`install-claude.sh`, `setup-claude.sh`, `verify-claude.sh`),
  the shipped runtime agent wrapper `images/tools/claude/claude.sh` (installed at
  `/opt/agent-vm/bin/claude`; a runtime payload, not a pin writer or hook) and
  the vendored installer. The native symlink `/opt/agent/.local/bin/claude`
  remains the pinned executable. The reader is the image's own `recipe-contract
  claude-pin` (ADR 0017), so the pin directory carries reviewed bytes only.
  `script/dev/pin-claude.sh` is the only writer of the generated files — the pin,
  both evidence files and the Dockerfile ARG. Nothing writes the key, the hooks or
  the reader: a key change is a reviewed diff, never a tool output. `images/tools/claude/` is **not**
  a base input. See [ADR 0013](adr/0013-claude-native-payload-pin.md).
- **`agy`** (`images/tools/agy/`): the `hash-only` pin, its three evidence files,
  the hand-written hook and verifier, and `ARG AGENT_VERSION_AGY`.
  `script/dev/pin-agy.sh` (the `avm-pin agy` subcommand) is the only writer of the
  generated files — the pin, the three evidence files and the Dockerfile ARG — and
  the only place the two channels are corroborated against **fresh** upstream
  bytes; the build re-checks the committed evidence instead of fetching it. Nothing writes the hook or the
  verifier. `images/tools/agy/` is **not** a base input — nothing in
  `images/base-inputs.sha256` covers it — because it records an agent selection the
  standard recipe owns, not a base input. See
  [ADR 0012](adr/0012-agy-hash-only-artifact-pin.md).

Each closure is published by its **own** transaction, and
`script/build/agent-versions.sh --write` runs them in the order agy → Claude →
Codex. They are not one atomic step: a bump that succeeds leaves the committed
closure and its ARG in place even if a later transaction then fails, and the
bumper's error output says which closures landed. Claude runs before Codex because
Codex stages from the Dockerfile Claude has already published, and the Codex
publication refuses a staged Claude ARG difference: Claude has its own owner
transaction, so no Codex proposal may carry a Claude edit.

The Pi and Claude agent wrappers seed their own optional state: the Pi wrapper
writes its Claude bridge configuration when `/agent-vm-state/pi` exists, and
the Claude wrapper copies stashed plugins and merges settings when
`/agent-vm-state` exists (creating `/agent-vm-state/claude`). Base and standard ship no
`/opt/agent-vm/seed.d`; the base still owns `/opt/agent-vm` permissions.

## Current pnpm ownership

Base owns `images/pnpm/`, authenticated bootstrap and the pnpm selection label.
dsh, Pi and its Claude bridge extension project own their four pnpm inputs
(`package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`, `pnpm-inputs.sha256`)
and their build-only preparation/comparison/install/runtime-check helpers; all
three inherit the base launcher without a private pnpm package. Copilot retains its
npm path until PR 4 of #42. The build-only Pi/extension helpers are mounted
read-only during the install and verify RUNs and never COPYed into the image:
whole directories (`images/tools/pi/`), the shared filesystem module
(`images/tools/pnpm-project.py`, `images/tools/pnpm-host-manager.py`), the pnpm
sources and the composed `recipe-contract` directory. The new
`images/tools/pi/prepare-project.py` is the single owning preparation driver for
a changed or refreshed Pi/extension selection, and the maintainer-only
`script/dev/adopt-pi-bridge-pnpm.sh` (`avm-pin adopt-pi-bridge-pnpm`) is the initial adoption driver that reads
the fixed reviewed baseline git objects and never runs from an ordinary
preparation. Historical transfer entries below are historical, not current
install instructions. See [runtime defaults](node-package-defaults.md),
[ADR 0003](adr/0003-dsh-graph-freeze.md),
[ADR 0011](adr/0011-pi-selected-shrinkwrap.md) and the
[migration ledger](standard-pnpm-migration.md).

## Selective migration manifest (historical)

Source and destination paths are identical for these payloads (headers and
READMEs may be adapted to their new owner):

- `images/install-zellij.sh`
- `images/recipe-contract/run-install.sh`
- `images/recipe-contract/download.sh`
- `images/recipe-contract/run-npm.sh` — historical: deleted in #52 when Pi and
  the bridge moved to the four pnpm inputs and the last two live callers left.
  The classified-transport receipt vocabulary is download-only from then on;
  the reviewed bytes remain in git history and no current helper, test or image
  executes it
- `images/recipe-contract/run-report.sh`
- `images/recipe-contract/` — the helper's `main` package and the shell wrappers;
  the predicates themselves live in `./internal` (see [ADR 0017](adr/0017-go-programs.md))
- `images/tools/dsh/install-dsh.sh`
- `images/tools/dsh/verify-dsh.sh`
- `images/tools/dsh/prepare-lock.sh`
- `images/tools/dsh/check-lock-update.js` — historical: deleted in #75 with the
  other Node adapters; the comparator is `recipe-contract dsh-lock-update`
- `images/tools/dsh/package.json`
- `images/tools/dsh/package-lock.json` — historical: deleted in #51 when dsh
  moved to the four pnpm inputs; the reviewed bytes remain in git history at
  `6c51509e949ea643b82515f5c8a53acd122861c0`
- `images/tools/pi/install-pi.sh`
- `images/tools/pi/install-pi-packages.sh`
- `images/tools/pi/verify-pi.sh`
- `images/tools/pi/prepare-lock.sh`
- `images/tools/pi/pi.sh`
- `images/tools/pi/import-shrinkwrap.mjs` — added in #52, build-only and mounted
  read-only during install/verify; never copied into the image
- `images/tools/pi/archive.py` — added in #52, build-only
- `images/tools/pi/installed-graph.mjs` — added in #52, build-only
- `images/tools/pi/prepare-project.py` — added in #52, build-only owning
  preparation driver (candidate stage, route selection, comparison, pin,
  frozen validation, four-input publication)
- `images/tools/pi/check-installed-bytes.mjs`, `check-runtime.mjs` — added in
  #52, build-only
- `script/dev/adopt-pi-bridge-pnpm.sh` — added in #52, maintainer-only initial
  adoption from the fixed reviewed baseline; never a runtime or build caller
- `images/tools/pi/seed-claude-bridge-config.sh` — historical: deleted in #398;
  Pi wrapper seeding now lives in `images/tools/pi/pi.sh`
- `images/tools/pi/README.md`
- `images/tools/pi/package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`,
  `pnpm-inputs.sha256` — the reviewed four pnpm inputs
- `images/tools/pi/dispatch/{1.7.0,1.5.0,1.4.0,0.87.0}.txt` — reviewed per-selection
  subcommand expectations used by the installer-generated dispatch data
- `images/tools/pi/package-lock.json` — historical: removed in #52 when Pi moved
  to the four pnpm inputs; the reviewed bytes remain in git history. No current
  helper, test, image or upgrade reads it
- `images/tools/pi/extensions/guest-credential-warning.js`
- `images/tools/pi/bridge/package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`,
  `pnpm-inputs.sha256` — the reviewed four pnpm inputs
- `images/tools/pi/bridge/package-lock.json` — historical: removed in #52 when
  the bridge moved to the four pnpm inputs; the reviewed bytes remain in git
  history
- `images/tools/pi/bridge/prepare-lock.sh`
- `images/tools/codex/install-codex.sh`
- `images/tools/codex/verify-codex.sh`
- `images/tools/codex/pin.json`
- `images/tools/codex/evidence/release.json`
- `images/tools/codex/evidence/codex-package_SHA256SUMS`
- `images/tools/codex/evidence/codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore`
- `images/tools/codex/evidence/codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore`
- `images/tools/opencode/install-opencode.sh`
- `images/tools/opencode/verify-opencode.sh`
- `images/tools/claude/install-claude.sh`
- `images/tools/claude/setup-claude.sh`
- `images/tools/claude/verify-claude.sh`
- `images/tools/claude/claude.sh` — added in #398, the Claude agent wrapper
  COPYed to `/opt/agent-vm/bin/claude`
- `images/tools/claude/seed-claude-plugins.sh` — historical: deleted in #398;
  Claude wrapper seeding now lives in `images/tools/claude/claude.sh`
- `images/tools/claude/pin.json`
- `images/tools/claude/claude-code-release-key.asc`
- `images/tools/claude/evidence/manifest.json`
- `images/tools/claude/evidence/manifest.json.sig`
- `images/tools/copilot/install-copilot.sh`
- `images/tools/copilot/verify-copilot.sh`
- `images/tools/copilot/README.md`
- `images/tools/codex/vendor/LICENSE`
- `images/tools/codex/vendor/NOTICE`
- `images/tools/codex/vendor/README.md`
- `images/tools/codex/vendor/install.patch`
- `images/tools/codex/vendor/install.sh`
- `images/tools/codex/vendor/install.upstream.sh`
- `images/tools/opencode/vendor/LICENSE`
- `images/tools/opencode/vendor/NOTICE`
- `images/tools/opencode/vendor/README.md`
- `images/tools/opencode/vendor/install.patch`
- `images/tools/opencode/vendor/install.sh`
- `images/tools/opencode/vendor/install.upstream.sh`
- `images/tools/claude/vendor/README.md`
- `images/tools/claude/vendor/install.patch`
- `images/tools/claude/vendor/install.sh`
- `images/tools/claude/vendor/install.upstream.sh`

Other mapping decisions:

| Source | Destination / disposition |
|---|---|
| `images/Dockerfile` | same path; tool-free facilities retained, obsolete helper/soft policy removed |
| `images/build.sh` | same path; rewritten as ordinary two-recipe convenience |
| `images/tools/{dsh,pi,codex,opencode,claude,copilot}/Dockerfile` | executable instructions consolidated in `images/standard/Dockerfile` |
| `images/tools/*/contract/*` | not copied; six canonical `images/recipe-contract` helpers bind-mounted directly |
| `images/tools/README.md` | rewritten for standard installer ownership |
| `images/min-agent-vm-version` | not migrated; obsolete launcher publication gate |
| `script/build/sync-recipe-contracts.sh`, `script/test/sync-recipe-contracts.sh` | retired; no copies to sync |
| `script/build/macos.sh` | excluded; launcher packaging |
| `script/build/{agent-versions,avm-pin,build-publication,dockerfile-label,npm-pin,publication-handover}.sh` | same paths; `avm-pin.sh` is the one owner of the writer's build line and of the PATH rule for a tree without `cmd/avm-pin`, `build-publication.sh` supplies the per-output lock and stage/rename publication used by the shared build wrappers, and `publication-handover.sh` is the marker/token proof that lets `avm-pin publish --owner` remove only the scratch an invocation created; the shell publication engine is deleted (#388); all pin writers publish through `internal/publication` |
| `images/tools/{dsh,pi}/upgrade-*.sh`, `images/tools/pi/bridge/upgrade-bridge.sh`, `images/tools/opencode/plugins/upgrade-plugins.sh` | same paths; stage in shell, then `exec avm-pin publish` so the shared Go owner (#262) owns every publication window, its report and its statuses |
| `script/test/{claude-installer,claude-wrapper,codex-installer,copilot-installer,copilot-verify,opencode-installer,pi-install,pi-prepare-lock,pi-verify,pi-wrapper,shipped-installer-contracts,tool-access,vendored-installers,install-zellij}.sh` | same paths; canonical-helper and central-Dockerfile adaptations |
| `script/test/shipped-tool-recipes.sh` | `script/test/standard-image.sh`, finished-image numeric-UID/report oracle, not recipe builds |
| `script/test/pi-layer-runtime.sh` | `script/test/pi-runtime.sh`, accepts BASE_IMAGE STANDARD_IMAGE |
| `script/test/shipped-installer-network.sh` | same path; migrated/adapted strict restricted-egress audit with canonical mounts and standard defaults (interface and native gating evidence from #263) |
| `script/test/{host-watchdog.sh,host-watchdog.py}` | same paths |
| `script/test/fixtures/t5-negative/Dockerfile` | same path; migrated/adapted disposable numeric-owner/group denial fixture for the finished-image audit (interface and native gating evidence from #263) |
| `script/test/fixtures/installer-egress/{addon.py,selections.tsv}` | same paths, exact-selection restricted-egress audit |
| `script/test/ci-contracts.sh` | image-only `script/test/contracts.sh` aggregate |
| `script/test/wrapper-seeding.sh` | added in #398; finished-image agent-wrapper seeding suite replacing `seed-hooks.sh` |
| `crates/agent-vm/tests/image_sources.rs` | independent test-only package, not a launcher workspace copy |
| `.github/workflows/{build-image,shipped-tool-recipes,pi-layer}.yml` | historical references only; replacement contracts/build-local/installer-network CI |
| all other launcher source/docs/workflows | excluded |

This migration includes maintenance (§5), retained/new audits (§6) and native
non-publishing CI (§7). The plan's retained-suite list says 18 but enumerates 17
paths; all 17 are retained. Source-only integrity tests run in the independent
`script/test/image-sources` package, never the launcher workspace. #263's own
native source/audit/strict-egress gates passed at its close-out; a publication
run (#264) does not re-claim that evidence, and new tests/CI do not imply that
native acceptance passed. Full standard builds and strict egress on both native
architectures remain mandatory before merge, and released-standard consumption
(anonymous digest/archive plus both native `msb` boots) is a separate
publication gate.

## Example images (`examples/layers/`)

This repository owns the example image definitions under
[`examples/layers/`](../examples/layers/README.md): `chrome-devtools`, `go-dev`,
`roc-dev`, `rust-dev` and `wirenboard-cpp`. Their committed inventory is
`EXAMPLES` in [`script/test/example-layers.sh`](../script/test/example-layers.sh),
which fails on a layer directory it does not name and on a name whose recipe is
gone, and `images/parent-pins.json` records every maintained recipe's parents; a
new example joins through those files, so no count is asserted here.
[#23](https://github.com/gregwebs/agent-vm-images/issues/23) imported all of them
but `roc-dev`, which this repository wrote in
[#291](https://github.com/gregwebs/agent-vm-images/issues/291); the import is
history, the set above is current.
They are user-owned boot images built `FROM` the released, digest-pinned standard
index, not launcher layers; the retired layer-composition contract (agent-vm
ADR-0003) is not revived. agent-vm keeps launcher responsibilities: capability
detection and its `defaults.rs` path constants, image selection/import and generic
boot-image/runtime tests. Installed launchers read no image sources.

Each of these images declares its runtime network requests on an OCI label
(`org.agent-vm.network-requests.image.<component>`), as the product images do
([ADR 0014](adr/0014-image-network-requests.md)). This repository owns that
contract too: `script/test/network_requests.py` (grammar, key scheme, source form,
ownership, built-image comparison), `script/test/network-requests-tests.py`, the
`script/test/network-requests-egress.sh` smoke with its `destination-probe.py`
and `run-in-image.sh` helpers, and the per-layer fixtures under
`script/test/fixtures/network-requests/`.

### Provenance and path mapping

Copied from agent-vm commit
[`d5d887677295b1468d6097c4b933850a88c1bc13`](https://github.com/gregwebs/agent-vm/tree/d5d887677295b1468d6097c4b933850a88c1bc13/examples/layers)
with `git archive` (committed bytes and modes only). Paths are unchanged:
`agent-vm/examples/layers/<p>` → `agent-vm-images/examples/layers/<p>`. Earlier
history lives in agent-vm. Bare `ADR-NNNN` and `#NNN` references in these files
name agent-vm records.

| Files | Disposition |
|---|---|
| `chrome-devtools/{Dockerfile,agent-vm-chrome-mcp}`, `rust-dev/verify-toolchain.sh` | byte-identical at import; `rust-dev/verify-toolchain.sh` gained the guest cargo release-cooldown check in [#159](https://github.com/gregwebs/agent-vm-images/issues/159) |
| `go-dev/{install-go,install-golangci-lint}.sh`, `rust-dev/install-verus.sh` | copied byte-identical; since [#33](https://github.com/gregwebs/agent-vm-images/issues/33) each prints the exact fetch URL immediately before `curl` ([ADR 0010](adr/0010-layer-build-ci.md)), so a withdrawn release names the URL in the build log. Pins, digests, retries and extraction order are unchanged |
| `go-dev/{install-gopls,verify-toolchain}.sh`, `go-dev/Dockerfile` | rewritten by [#103](https://github.com/gregwebs/agent-vm-images/issues/103): gopls is built from a committed module closure instead of `go install pkg@version` (see [Go: reviewed gopls closure](#go-reviewed-gopls-closure-103)) |
| `{rust-dev,wirenboard-cpp}/Dockerfile`, `rust-dev/install-rust.sh` | comments only: launcher file references qualified as agent-vm's; the rust-dev pin comment states the policy below |
| `README.md` | launcher links made absolute; build-from-checkout section; check ownership and pin policy point here |

| Check (agent-vm, before) | Owner after |
|---|---|
| `script/test/chrome-example-contract.sh` Dockerfile/wrapper content | here: `script/test/example-layers.sh` (literal paths) |
| same script, marker/wrapper paths vs `crates/agent-vm/src/defaults.rs` | agent-vm (see below) |
| `script/test/chrome-layer-runtime.sh` runtime checks | here: `script/test/chrome-example.sh` / `example-layers.yml`; API-1 composition case retired (no layer-composition contract) |
| `script/test/ci-contracts.sh` `bash -n` + shellcheck of the wrapper and Go/Rust installers | here: `script/test/example-layers.sh`, default shellcheck severity |
| `script/check-rust-toolchain.sh` rust-dev digest-verification requirement | here: `script/test/example-layers.sh` |
| same script, rust-dev `ARG` values vs agent-vm pins | retired; policy below |

`script/test/contracts.sh` runs `example-layers.sh` in both modes and its
`--self-test` mutation controls in default mode.

### Chrome MCP pin

[#41](https://github.com/gregwebs/agent-vm-images/issues/41) makes the example's
`chrome-devtools-mcp` selection a maintained payload rather than a build-time
fetch. Its owned files are:

- `examples/layers/chrome-devtools/data/chrome-devtools-mcp/`: the four pinned inputs
  `package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml` and
  `pnpm-inputs.sha256` that the image installs from.
- `examples/layers/chrome-devtools/chrome-devtools-mcp.sh`: the build helper
  (`check`, `install`, `verify`, `resolve`), bind-mounted at build time and never
  stored in the image.
- `examples/layers/chrome-devtools/data/chrome-devtools-mcp.sigstore.json`: the npm
  SLSA provenance bundle kept as review evidence; not copied into the image.
- `script/build/chrome-mcp-provenance.sh`: repo-only trusted identity and
  verification helpers, sourced by the updater and by
  `script/test/chrome-example.sh`.
- `script/dev/upgrade-chrome-devtools-mcp.sh`: repo-only maintainer-host writer
  of the five files above.

The updater is the only writer of the committed inputs; the helper's `resolve`
writes a lock into a maintenance directory, and a build only verifies the
committed bytes. Maintenance is host-only (see
[CONTRIBUTING](../CONTRIBUTING.md#chrome-example-mcp-maintenance)); no build
step resolves or refreshes a selection. Chrome capability paths are unchanged:
the example still writes `/etc/agent-vm-capabilities/chrome-devtools-mcp` and
installs `/usr/local/bin/agent-vm-chrome-mcp`.

### Chrome capability paths

The example writes `/etc/agent-vm-capabilities/chrome-devtools-mcp` as its last
build step and installs `/usr/local/bin/agent-vm-chrome-mcp`; agent-vm's
`CHROME_MCP_CAPABILITY_PATH` / `CHROME_MCP_WRAPPER_PATH` must name the same paths.
Each side checks its own literals. agent-vm additionally reads this example
through its release-pinned `vendor/agent-vm-images` submodule once that pin
includes `examples/layers/`; until then agreement is by these mirrored literals,
not a cross-repository read. An image-only literal/recipe path change can escape
launcher detection until the release pin advances; that later read checks release
source, not a published example image. Changing either path is a coordinated
change in both repositories. The standard image must not supply Chrome, the wrapper or the
marker. `example-layers.sh` scans only the current base/standard recipe text for
direct forbidden tokens; it does not inspect the released parent filesystem or
helper-installed content. Harmless comments containing those tokens also fail.

### Rust, Verus and kache pins

agent-vm owns the canonical selections for the Rust channel in its
`rust-toolchain.toml` and the Verus release/digest in its
`.github/workflows/verus.yml`. `examples/layers/rust-dev/Dockerfile` mirrors them
(`ARG RUST_TOOLCHAIN`, `ARG VERUS_RELEASE`, `ARG VERUS_SHA256`).

Bump order: agent-vm lands its pin bump first; then a PR here moves the mirrored
selection (both Verus values together), citing the agent-vm commit.

kache is the exception: no other repository pins it, so this example owns the
selection and its bump order. `ARG KACHE_VERSION`, `ARG KACHE_AMD64_SHA256`,
`ARG KACHE_ARM64_SHA256` and `ARG KACHE_RELEASE_CERT_SHA256` move together with the
evidence in `examples/layers/rust-dev/data/kache/` — the two published `.sha256`
sidecars and the release key. A version bumped without re-downloading that
evidence fails `script/test/example-layers.sh` and then the build.

#### Rust: reviewed closure, not a channel name (#102)

`examples/layers/rust-dev/data/rust-toolchain/` is the reviewed input set for the
Rust layer and the example owns it, like the Chrome MCP pin:

- exact `rustup-init` per architecture with its original upstream `.sha256`
  sidecar bytes as evidence;
- the original signed `channel-rust-<version>.toml`, its `.sha256` and detached
  `.asc`, and Rust's release key (primary fingerprint
  `108F66205EAEB0AAA8DD5E1C85AB96E6FA1BE5FE`);
- SHA-256 and detached OpenPGP signature for each selected archive: `rustc`,
  `cargo`, `rust-std`, `clippy-preview`, `rustfmt-preview` for the GNU host and
  `rust-std` for the matching musl target, for both `linux/amd64` and
  `linux/arm64`.

`rust-dev-helper` verifies and installs this: its `check` and `verify-installed`
verbs landed in #187 slice 2 and its `install` verb in #231. It applies the same
rules in the same order with the same diagnostics, and it fetches only the seven
URLs the pin names with one attempt, no redirects and the Python bounds. The
`rust-dev` image build runs no Python and its apt line carries no `python3`.
The Python reader that was the host-only differential oracle until slice 4b of
#232 is deleted (#245), so this helper is the only implementation and the pins
suite asserts its behaviour alone. The writer is `avm-pin rust-toolchain`, which
stages through the same `toolchain` package the image's helper compiles (#232
slice 4a).
The `rustup-init` binaries carry no detached signature for 1.28.2, so `pin.json`
records a **scoped, dated, per-architecture hash-only exception** with exact
URLs/digests, upstream `.sha256` and installation-document evidence, reviewer and
a reassessment condition; it is not a claim that the bootstrap publisher is
authenticated. Signed archives are verified, not excused. Decision and rejected
alternatives: [ADR 0007](adr/0007-rust-example-toolchain-pins.md).

#### kache: a signature-verified release artifact

`examples/layers/rust-dev/data/kache/` holds the reviewed evidence for the pinned
kache release: the published `.sha256` sidecar for each static musl tarball and
the release key ("Kunobi Release Signing <feedback@kunobi.ninja>", RSA-4096,
fingerprint `6069 18FD A7F1 854E 78B6 83CE 9A99 0E6B CBCC A73B`). The key is
https://r2.kunobi.com/kache/apt/gpg.key, the one the vendor signs its apt
repository with; the release workflow's copy of the same certificate lives in
repository secrets, so that URL is the only published form. Its authorship is
established at review time by TLS from the vendor's domain and by that apt use —
not by a web of trust, and there is no attestation or transparency-log entry to
check.

`install-kache.sh` refuses a key that does not hash to `ARG KACHE_RELEASE_CERT_SHA256`, a
sidecar that does not record the pinned digest, a tarball that does not hash to
it, a published sidecar that differs from the committed one, a tarball whose
detached `.asc` does not verify against the committed key, an archive member
outside `{kache, kache-engine, kache.asc, kache-engine.asc}`, and a binary that
does not report `kache <ARG KACHE_VERSION>`. Both binaries of the paired release
are installed. From the same verified bytes it also creates the C/C++
compiler-name shims in `/opt/kache/shims` — native symlinks to the installed
binary, kache's `.kache-shims` marker, and the six canonical C/C++ names, with
`cargo` and `rustdoc` deliberately left out — and refuses a farm of any other
shape, so a release that adds, drops or retargets a link fails the build instead
of changing the compiler a guest runs. Nothing resolves `latest`, and a refused
download installs nothing. The layer's own `rust-dev-helper kache-probe`, built by
the recipe's first `FROM`, then decides the `kache doctor
--probe --json` report in the `--network=none` verifier, because `doctor` exits 0
with findings, and requires the report to call the shims active and the store's
filesystem host-local.

`kache-config.toml` is the layer's other kache input: an image-owned policy
installed as `/opt/kache/config.toml` and selected with `ENV KACHE_CONFIG`, with
`ENV KACHE_CACHE_DIR` naming the same store path so kache's environment wins
over any file. It keeps the store on the sandbox's own disk
(`/var/tmp/kache`) — never in `$HOME`, which is a host-backed mount in a sandbox
and whose WAL index has corrupted once — and points only the content-addressed
remote at `/mnt/kache-remote`, with a 4 GiB local bound and
`gc_evict_shared = false` so eviction stays local. It is installed after the
verifier on purpose — the verifier is specified against a kache with no remote
configured, and a remote makes the daemon checks mandatory — and the build reads
all five effective values back with the pinned binary, so an unparsable file or a
wrong value fails here rather than in a guest.

The verifier itself never sees that policy: it unsets `KACHE_CONFIG` and
`KACHE_CACHE_DIR`, because it proves the installed binaries against a scratch
store it can delete, and the same script runs a second time inside the finished
image (from `script/test/rust-example.sh`), where those variables are inherited.

The decision and its rejected alternatives are in
[ADR 0015](adr/0015-kache-compiler-cache.md).

What that does not prove: that the release is safe. Maintenance is a
maintainer-host step, never a build step: download the new per-architecture
tarballs, their `.sha256` sidecars and the key, confirm the digests, replace
`kache/` and move the four ARGs together.

Only `script/dev/upgrade-rust-toolchain.sh` writes these files, on a maintainer
host (it refuses `GITHUB_ACTIONS=true`). It stages with `avm-pin rust-toolchain`
-- the layer's own `toolchain` package reached through the root module's replace --
and owns the publication transaction, its rollback and its signal states. It authenticates the entire
two-architecture closure without executing the foreign bootstrap and publishes
the pins, evidence and the Dockerfile `ARG RUST_TOOLCHAIN` assertion as one
transaction:

```bash
bash script/dev/upgrade-rust-toolchain.sh 1.100.1 --rustup 1.28.2 \
  --key /absolute/reviewed/rust-key.gpg.ascii \
  --review-bootstrap-exception "$(date -u +%F)" --reviewer gregwebs
bash script/dev/upgrade-rust-toolchain.sh 1.100.1   # expected: unchanged
bash script/dev/upgrade-rust-toolchain.sh --check  # offline
```

A changed bootstrap identity prints `hash-only bootstrap exception requires
renewed review` and publishes nothing; the review date and reviewer come from a
human. Never hand-edit a pin or renew the date to clear a failure. Status `3`
means an undecided rollback: recover the retained directory before further
commits.

First use is bounded: the image exports `RUSTUP_AUTO_INSTALL=0` and persists
`auto-install disable` and `auto-self-update disable`, so an ordinary `cargo`,
`rustc`, `cargo clippy` or `cargo fmt` invocation that needs an absent toolchain,
tool or target fails locally instead of downloading. The selected channel, its
five host components and the musl standard library work with no Rust
distribution access. A project `rust-toolchain.toml` that only declares extra
components or targets may still build; a command that needs them fails.
`RUSTUP_TOOLCHAIN` and `CARGO_HOME` are deliberately not exported, so project
selection keeps working and cargo keeps its per-user `$HOME/.cargo` cache. The
image also exports Cargo's `CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE="1 week"` and
`CARGO_RESOLVER_INCOMPATIBLE_PUBLISH_AGE=deny`, so a fresh dependency resolution
prefers releases at least a week old; the environment outranks project config,
and a guest can opt out per command or in its own config. The guard is
best-effort: existing `Cargo.lock` selections stay, `cargo install` ignores the
cooldown, registries without publish times are unaffected, and older cargo
toolchains ignore the settings. An explicit guest `rustup install/add/update` is
outside the guarantee, as are project dependencies.

Machine-checked here: the committed closure (file set, digests, checksum lines,
key identity, manifest signature, manifest-derived selection, ARG equality), the
exact installer/verifier RUN shapes and mounts, `--network=none` on the verifier,
the absence of a runtime `CARGO_HOME`/`RUSTUP_TOOLCHAIN`, both cargo
release-cooldown ENVs and the verifier check that resolves an old and a young
crate version against a local registry, the kache wrapper ENV,
the C/C++ shim farm its installer creates and the PATH that leads with it, its
installer shape, the kache policy file, the two ENVs that select it (including
the store's path outside `$HOME`) and that it is installed after the verifier,
the kache evidence hashing to its ARGs, banned live-bootstrap or
mutable-channel tokens, and the Verus smoke shape — by
`script/test/example-layers.sh`. Hermetic behaviour:
`python3 script/test/rust-toolchain-pins.py` and
`go test ./script/test/pinsuite/rustmaintenance`. Native evidence:
`bash script/test/rust-example.sh --platform linux/arm64|linux/amd64` on a
native daemon. Equality with agent-vm's current selections is still not
machine-checked (see below).

#### Go: reviewed gopls closure (#103)

`examples/layers/go-dev/data/gopls-closure/` is the reviewed input set for the Go
layer's language server, and the example owns it:

- `go.mod`: the canonical wrapper module (`tool golang.org/x/tools/gopls`, every
  selected module as an indirect requirement);
- `go.sum`: the full tidy checksum set (both `h1:` and `/go.mod` lines);
- `gopls.go.mod`: the root module's upstream `go.mod` bytes, hash-bound by its
  committed `/go.mod` line;
- `THIRD_PARTY_LICENSES`: the reviewed notice files, length-framed with per-file
  digests;
- `pin.json`: the record binding all four by digest, plus the reviewed scope
  (root, `go.mod`, `go.sum`), the dated module-channel determination, the
  unauthenticated proxy provenance and the partial VCS signature inventory.

The layer's own Go helper is the only program that verifies or installs this (#251;
#254 deleted the Python reader that preceded it). Ordinary builds run one
`go build -mod=readonly` in an environment
the helper constructs (no inherited `GOFLAGS`/`GOPROXY`/`GONOSUMDB`/`GOENV`,
`GOTOOLCHAIN=local`, proxy without `,direct`, explicit sumdb key, private caches,
`CGO_ENABLED=0`, `GOOS=linux` and the image's `GOARCH`), then require the
binary's own build info to report the pinned compiler and exactly the reviewed
modules and sums before publishing anything. `GoCommand` is closed to four
members, so a graph or checksum refresh is not expressible at build time.
Decision and rejected alternatives: [ADR 0008](adr/0008-go-example-gopls-closure.md).

Only the gopls writer — `avm-pin gopls-upgrade`, reached through
`script/dev/upgrade-gopls.sh` — writes these files, on a maintainer host (it
refuses `GITHUB_ACTIONS=true`). It stages the whole two-architecture closure with
the layer's pinned Go, verifies every new sum through the checksum database,
cross-builds both Linux targets from the staged files with `GOPROXY=off`, and
publishes the five closure files plus the Dockerfile `ARG GOPLS_VERSION` assertion
as one transaction:

```bash
bash script/dev/upgrade-gopls.sh v0.23.0 \
  --review-determination "$(date -u +%F)" --reviewer gregwebs
bash script/dev/upgrade-gopls.sh v0.23.0   # expected: unchanged
bash script/dev/upgrade-gopls.sh --check   # offline
```

A changed root, sum set, notice layout, signature inventory or policy prints
`module-channel determination requires renewed review` and publishes nothing; the
review date and reviewer come from a human who reviewed that exact proposal (the
refusal retains the proposed bytes, and `--proposal DIR` binds a later approval
to them). Status `3` means an undecided rollback: recover the retained directory
before further commits.

First use is bounded by `GOTOOLCHAIN=local`: a project asking for a newer
toolchain fails locally instead of downloading one. A guest's own `go get`,
`go install` or module download is outside the guarantee, as are project
dependencies.

Machine-checked here: the committed closure (file set, digests, canonical
`go.mod`, both checksum kinds, root evidence, notice sections, review scope,
all four ARG-derived assertions), the exact installer/verifier RUN shapes and
mounts, `--network=none` on the verifier, exactly one `ENV GOTOOLCHAIN=local`, the
absence of any other `GO*` policy ENV, and banned unpinned-install /
graph-regeneration / checksum-bypass tokens — by `script/test/example-layers.sh`.
Hermetic behaviour on a pinned native Go:
`go test -count=1 ./script/test/pinsuite/goplspins` and
`go test -count=1 ./script/test/pinsuite/goplsmaintenance`. Native
evidence: `bash script/test/go-example.sh --platform linux/arm64|linux/amd64
--no-cache` on a native daemon, including a real LSP session and a hard
content-replacement negative.

The image-source helper scan does **not** cover the new helper today: its
inventory is empty because of
[#116](https://github.com/gregwebs/agent-vm-images/issues/116), so a green
`cargo test` is not helper coverage. Retained-archive authentication and the
per-module signer policy remain
[#115](https://github.com/gregwebs/agent-vm-images/issues/115)'s.

### Landing order

1. This repository adds `examples/layers/` and its checks (#23).
2. agent-vm removes its copy, retargets its checks/docs, and leaves a pointer
   here ([agent-vm follow-up](https://github.com/gregwebs/agent-vm/issues/293)). Until then agent-vm's copy is frozen migration
   material; do not edit both.
3. When agent-vm adopts a standard release built from a commit containing
   `examples/layers/`, its submodule-based Chrome agreement read activates.

Every example build is covered by CI: `example-layers.yml` builds each
`examples/layers/` context cold on amd64 and arm64, path-filtered to that
context's inputs ([ADR 0010](adr/0010-layer-build-ci.md)). CI still publishes no
example image, and only `chrome-devtools` has runtime coverage.

## Maintained OpenCode 2 additions

These are new maintained sources, not changes to the historical transfer above.
The plugin is a new pnpm consumer; existing Pi/bridge/Copilot migration stays
with #42 (dsh moved in #51, below). Ownership covers:

- Runtime payloads: `images/tools/opencode/opencode.json`,
  `images/tools/opencode/plugins/{package.json,pnpm-lock.yaml,pnpm-workspace.yaml,index.js}`.
- OpenCode build/maintenance helpers:
  `images/tools/opencode/{install-opencode.sh,install-opencode-plugins.sh}` as entry
  points,
  `check-claude-runtime.mjs`, `probe-opencode.py`, `check-claude-payload.mjs`,
  `plugins/{check-lock.mjs,pin-pnpm-inputs.mjs,upgrade-plugins.sh}` and extended `README.md`.
  `verify-opencode.sh`, `verify-opencode-plugins.sh` and `plugins/prepare-lock.sh`
  are entry points only; the policy is `recipe-contract opencode-verify`,
  `opencode-verify-plugins` and `opencode-prepare-lock` in `./internal/opencode`
  (ADR 0017, #218). `install-opencode.sh` and `install-opencode-plugins.sh` are entry
  points too, over `opencode-install` and `opencode-install-plugins` (#219). The
  `.mjs` programs stay Node because they are the plugin's own runtime. `probe-opencode.py` also stays, as Python: it is the program the released
  image's self-certification renders, and that guest payload has no network, no
  mounts and no composed helper (ADR 0017, #185).
- Shared build-only helpers: `images/recipe-contract/run-pnpm.sh` and the composed
  `recipe-contract` helper (its `pnpm-environment` subcommand is the environment guard,
  and `internal/opencode` calls that rule in process rather than through a second copy).
- Pinned install inputs: `images/tools/opencode/plugins/pnpm-inputs.sha256` records the reviewed bytes of
  `package.json`, `pnpm-lock.yaml` and `pnpm-workspace.yaml`. The build verifies those bytes rather than
  interpreting YAML; OpenCode does not import the shared build-only graph parser. `check-lock.mjs`
  verifies the pins and still asserts the manifest policy structurally, and `pin-pnpm-inputs.mjs`
  (developer-only, never copied into an image) is the only writer. The manifest is pinned so the
  reported selection cannot disagree with the pinned lockfile.
- Tests: `script/test/{opencode-pnpm-prepare-lock.sh,opencode-pnpm-install.sh,opencode-pnpm-upgrade.sh,opencode-plugins-verify.sh,opencode-plugins-verify.py,opencode-probe.py,opencode-egress.py,pnpm-inputs.mjs,run-pnpm.sh}`.
  The Go unit and fixture tables are `internal/opencode` (one test file per
  subcommand plus the child-runner and order tables); the shell and Python suites
  above stay the black-box oracle.
- Independent audit/runtime/release helpers:
  `script/test/{opencode-audit.py,opencode-audit-tests.py,opencode-access-files.py,opencode-input-audit.py,opencode-guest-audit.sh,opencode-runtime.sh,opencode-runtime-mutations.py,opencode-pnpm-policy.py,render-released-agent-probe.py}`.
- Fixtures: `script/test/fixtures/{opencode-server.py,opencode-query.js,opencode-compose.sh}` and
  `script/test/fixtures/installer-egress/opencode-plugins.py`.

The existing standard recipe, final gate, certification/wire/version/upgrade
suites, Rust source guards, egress addon/selections, release selection plumbing,
rendered guest probe and explicitly enumerated contracts/native CI remain their
existing owners. No executable maintenance helper ships in the image.

## Guest shell defaults

The standard image owns the interactive shell a person gets; the base building
block and its committed input manifest are unchanged. zsh and bash-completion
are official Debian packages (floating distro input), so no new pin or writer
owns them.

- Runtime payload: the reviewed blocks `images/standard/shell/{bash.bashrc,zshrc}`,
  appended by `images/standard/Dockerfile` to `/etc/bash.bashrc` and
  `/etc/zsh/zshrc`. The guest HOME is the caller's mount, so a user-level file
  cannot be the image's. Appending keeps each distro file's key bindings and
  command-not-found helper, and a user-owned `~/.bashrc`/`~/.zshrc` is still read
  after the system file.
- Build-only certification: `images/standard/verify-shell.sh`, bind-mounted, never
  COPYed. It probes both shells interactively under a scratch HOME, so a block the
  shell never reaches, a moved append, a lost completion or a replaced history
  fails the build instead of shipping. `script/test/standard-image.sh` adds the
  finished-image presence checks.

## dsh pnpm migration (#51, PR 2 of 4 for #42)

dsh is now an image-owned pnpm project. Its owning sources are:

- Reviewed inputs: `images/tools/dsh/{package.json,pnpm-lock.yaml,pnpm-workspace.yaml,pnpm-inputs.sha256}`.
- Preparation, installation and verification:
  `images/tools/dsh/{prepare-lock.sh,install-dsh.sh,verify-dsh.sh}` are entry
  points only; the policy is `recipe-contract dsh-prepare-lock`, `dsh-install` and
  `dsh-verify` in `./internal/dsh` (ADR 0017, #184). `upgrade-dsh.sh` keeps its
  path and usage and is a locator: it `exec`s `avm-pin dsh-upgrade --project DIR …`,
  whose policy is `./internal/dshwriter` (#263). The shared staging verbs stay
  children of that verb, run from the directory `project.py contract-dir` authorized.
- Shared build-only boundary: `images/tools/pnpm-project.py` and
  `images/tools/pnpm-host-manager.py`. The filesystem/manager/publication
  implementation moved here when Pi and its bridge began sharing it, so one
  security boundary serves all three consumers instead of three drifting copies.
  A frozen consumer table (`dsh` `/opt/agent-vm/dsh`, `pi` `/opt/agent-vm/pi`,
  `bridge` `/opt/agent-vm/pi-packages`) carries each production prefix, command,
  scratch token and host-acquisition variable prefix; capabilities carry their
  consumer, so scratch, cleanup, manager selection and publication derive policy
  from the authorized object and never re-select it from an argument. The module
  owns filesystem authorization and the handled-failure four-input publication
  and is not a lock parser. `authorize_stage` is the separate bootstrap authority
  for a first import: a private `0700` child of the consumer's scratch parent
  (production) or of the invocation's authorized root (fixture), disjoint from
  every production prefix, the contract directory, the reviewed pnpm sources, the
  checkout, the base pin, the status destination and any caller-named source, and
  it can only stage — never install, publish to the live prefix or write status.
- dsh adapters: `images/tools/dsh/{project.py,host-manager.py}` load the shared
  module through `sys.modules` (one instance, so capability types keep one
  identity), re-export it unchanged and supply the dsh consumer. Every dsh entry
  point and every Go helper subcommand asks this adapter for the rules it needs
  (`authorize`, `authorize-runtime`, `guard`, `contract-dir`, `scratch`,
  `cleanup`, `manager`, `publish`, `command-identity`, `remove-install`), so the
  layer still needs `python3` at install time until #62 moves the module; the
  install and verify RUNs keep the one read-only mount of `tools/pnpm-project.py`
  at `/tmp/pnpm-project.py`, which is where the adapter's `../pnpm-project.py`
  resolves. The shared CLI requires `--consumer dsh|pi|bridge`; the
  adapters reject the flag.
- Other build-only dsh helpers: `images/tools/dsh/check-runtime.mjs` stays Node
  because it exists to exercise Node. The bounded web readiness driver is
  `recipe-contract dsh-probe`, which owns the deadlines, the private process group,
  the token handshake, the teardown and the Linux listener-ownership proof.
  The shared module's `contract-dir` verb authorizes the composed contract
  directory and accepts exactly these shapes: the production build mount
  `/tmp/recipe-contract` with a `/opt/agent-vm/dsh` prefix, a directory inside an
  authorized fixture root, the checkout's own tracked `images/recipe-contract`, or
  the composed directory that checkout's `script/build/recipe-contract.sh --native`
  published (`target/recipe-contract/OS-ARCH/out`), with prefixes below that
  checkout or inside the invocation's scratch root (`AGENT_VM_SCRATCH_ROOT`, the
  developer-upgrade spelling of the same capability, which never claims a fixture
  root it does not have). The dsh entry points call that verb first and then exec the
  helper it names, so directory authorization precedes the environment guard rather
  than the other way round: the guard cannot run before the program that performs it
  has been located, and `verify-dsh.sh` may not fall back to a fixed mount. The guard
  authorizes the same directory itself (it executes `pnpm-environment` from it), so
  the ordering change costs nothing and is deliberate. The graph reader, comparator,
  derivation and staging helpers are `recipe-contract` subcommands (`pnpm-lock`,
  `dsh-lock-update`, `dsh-cordis-overrides`, `dsh-upgrade-stage`) reaching
  `images/recipe-contract/pnpmlock`; `pnpm-host-manager.py` represents the
  authenticated stock manager as argv for host maintenance (`pnpm-project.py
  manager`), and production refuses its `{AGENT_VM_DSH,PI,BRIDGE}_PNPM_PACKAGE|_ARCHIVE|_NODE`
  variables instead of accepting a host-selected manager. Neither module holds a
  pnpm rule of its own: the pin, archive digest, member inventory, package checks
  and the installed-distribution audit are `recipe-contract pnpm-extract` and
  `pnpm-verify`, called through the composed helper the invocation already
  authorizes. None of these ship in the image.
- Maintenance: `images/tools/dsh/upgrade-dsh.sh` (a locator; `avm-pin dsh-upgrade`
  stages, gates and publishes four inputs and the central Dockerfile in one in-process
  publication, with the Cordis proposal/approval route).
- Tests: `script/test/{dsh-project.py,pnpm-project.py,standard-node-layout.py,standard-node-policy.sh,standard-node-policy.py,standard-node-policy-self-test.py,standard-node-consumers.sh,standard-node-consumers.py,standard-node-dsh.py}`, `go test ./script/test/pinsuite/upgradescripts`,
  the preparation and owning-install suite as `go test ./script/test/pinsuite/dshpreparelock/...` (the rows and the fixture package the boundary control lives in, #284)
  (`script/test/dsh-prepare-lock.sh` is deleted, #266),
  the installed-payload gate as `go test ./script/test/pinsuite/dshverify`
  (`script/test/dsh-verify.sh` and its `install.py`, `web.py` and
  `dsh-verify-mutate-manager.py` fixtures are deleted, #265),
  fixtures `script/test/fixtures/{dsh/bin.js,dsh/oracle.mjs,dsh/strip-cordis-overrides.mjs,standard-node-dsh.py,standard-node-policy.py}`
  and derivation/update lock fixtures under `script/test/fixtures/pnpm-lock/`.
  `dsh-project.py` owns dsh's behaviour through the shared module and its adapter
  parity; `pnpm-project.py` owns the consumer table, the bootstrap stage and the
  transaction's absent-destination and mode behaviour.
- Rules and evidence: [ADR 0003](adr/0003-dsh-graph-freeze.md) and the
  [migration ledger](standard-pnpm-migration.md).

Two implementations answer different questions and must not be merged: the
production graph validator (`images/recipe-contract/pnpmlock`, CLI
`recipe-contract pnpm-lock`) parses the reviewed lock and enforces policy, identity
and per-context peers; the
independent Python filesystem oracle (`script/test/standard-node-layout.py`)
reads only a virtual extraction of a finished image and resolves the installed
files, links and manifests with no production parser import. Neither replaces
the runtime probes.

## Bounded pnpm primitives (#42, PR 1)

The `recipe-contract` helper (`pnpmlock`, `pnpmenv`, `dshupgrade`,
`internal/document`, and issue #52's `internal/candidatestage`) and its committed
Go vendor closure
(`vendor/go.yaml.in/yaml/v3`) are build-only data validators, not runtime payloads.
They replaced the Node `pnpm-lock.mjs` and its npm `vendor/yaml/` distribution in
#75. The [parser ADR](adr/0001-build-only-pnpm-graph-parser.md) owns the
trust/update boundary, the pin and the compatibility ledger. OpenCode retains its independent byte-only checker.
PR 1 (historical) changed no consumer, production lock, failure producer or
standard recipe. dsh has since adopted the parser in #51 (above); Pi, bridge and
Copilot still use their current npm paths until their own slices.

The public check/graph/pin CLI, hostile fixtures, explicit vendor inventory tests,
generic access `--tree` and primitive-only native harness are prerequisite
interfaces, not consumer acceptance. The exact future workspace configs must be
regenerated and cold-installed in their owning slices. Rust owns source/path
boundaries and runs this CLI as a syntax adapter for the migrated dsh project;
Node owns graph, vendor digest and mutation checks.
See [contributor commands](../CONTRIBUTING.md#bounded-pnpm-primitives).

Issue #52 adds two build-only subcommands under the same boundary:
`pnpm-selection-update` (one comparator for every consumer kind) and
`pnpm-lock-candidate`, which captures a private unpinned preparation candidate
through an inherited descriptor. Neither is a runtime payload or a production
prefix capability, and no consumer, lock or failure producer moves in that
primitive commit.

The [terminal-failure ADR](adr/0002-pnpm-terminal-failure-boundary.md) records why
pnpm remains hard-only and the proposed bridge-only loss of degraded transport
classification. Maintainer acknowledgement on #42 is required before PR 3 removes
that producer. No receipt clearing or adapter retirement occurs in PR 1.
