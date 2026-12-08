# 0019: The image ships no Pi Antigravity provider

Status: accepted. Supersedes [0016](0016-pi-antigravity-provider.md), which
accepted the provider as an image-owned Pi extension package. Numbering note:
0018 was already taken by the release-cooldown record when this decision was
written, so this record takes the next free number.

## Context

ADR 0016 shipped `pi-antigravity` as a second image-owned Pi extension package:
its own reviewed pnpm project, its own `/opt/agent-vm/pi-antigravity` prefix, its
own status record, a third `--extension` in the warning wrapper, and one
reviewed `trustPolicyExclude` entry because the then-selected `0.11.0` is
published without the provenance its predecessors carry.

The provider did not work well enough to certify. A guest that selects it gets a
worse experience than the alternative the image already ships: the same vendor's
`agy` CLI, installed at `/usr/local/bin/agy` from the pinned artifact (ADR 0012)
and declared as an agent with its own network requests (ADR 0014, section J).

## Decision

**The standard image installs, verifies and declares no Pi Antigravity
provider.** A guest that wants Antigravity runs `agy` directly.

Removed with it, because each exists only to serve this one payload:

- the reviewed project `images/tools/pi/antigravity/` and its two maintainer
  entry points (`prepare-lock.sh`, `upgrade-antigravity.sh`);
- `images/tools/pi/install-pi-antigravity.sh` and its focused suite;
- the Dockerfile `ARG AGENT_VERSION_PI_ANTIGRAVITY`, its
  `org.agent-vm.version.pi-antigravity` label, the prefix `COPY`, the install
  `RUN` and the build-arg pass-throughs;
- the wrapper's `ANTIGRAVITY_EXTENSION` seam and the
  `AGENT_VM_PI_NO_ANTIGRAVITY` opt-out;
- the verifier's provider gates, registration probe and
  `pi-antigravity` status record, including the third slot the absence decision
  authorised and the third root its retirement inventory deleted;
- the third consumer in `images/tools/pnpm-project.py`, and the fourth
  `pnpmlock.Kind` in the Go graph policy (the antigravity workspace shape, its
  `autoInstallPeers: false` and its exact-versioned trust exception);
- the fourth reviewed project in `prepare-project.py`, whose `bootstrap` verb
  existed only for a project with no npm baseline — no remaining consumer needs
  it, so the verb is gone too;
- the `pi-antigravity` selection in release metadata, the released-agent probe
  and the finished-image oracles.

`agy` is untouched: its artifact pin, installer, verifier, `org.agent-vm.version.agy`
label and its network-request declaration stay exactly as they are. This record
removes a Pi extension, not the vendor CLI.

### What this deliberately does not claim

The provider was never certified beyond a build-time registration probe, so this
is not a regression report and names no defect. The decision is narrower and
honest: a payload that the operator will not stand behind is not shipped, and a
half-supported second route to the same vendor would cost every future Pi review
work that buys nothing over `agy`.

## Consequences

- Pi has one image-owned extension package (the Claude bridge). The wrapper
  loads mandatory, bridge, Codex — three `--extension` flags in that order.
- The Pi feature's absence decision authorises a smaller tuple: two regular
  leaves (the warning wrapper and the seed hook), two owned directory roots
  (extensions and the bridge payload) and the bridge status record.
- `recipe-contract pnpm-lock` accepts `dsh|pi|bridge`. The Go workspace policy
  keeps no antigravity shape, so a stale project of that shape in a caller's tree
  is refused by the closed `Kind` rather than silently re-checked.
- A guest that removes `pi-antigravity` — or never had it — is not a failure
  case: nothing in the image names it any more.
- Release metadata loses the `pi-antigravity` selection. Anything downstream that
  read that key must read `agy`'s selection instead.
