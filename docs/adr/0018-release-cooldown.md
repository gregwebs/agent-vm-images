# ADR 0018: cool every floating release selection by seven days

Status: accepted (2026-12-08).

## Context

The maintenance bumpers resolved a floating tag directly: `agent-versions.sh`
read each single-slot installer's "latest" (GitHub's `releases/latest`, npm's
`latest` dist-tag, or the Claude native channel), and the `upgrade-*.sh` scripts
defaulted to npm's `latest`. A release published minutes earlier was therefore
adoptable, with no reviewed interval in which a regression could surface. The
committed pins made the result reviewable, but review of a version number is not
a soak.

pnpm already carries `PNPM_CONFIG_MINIMUM_RELEASE_AGE=1440` (one day) for the
lock-backed projects. That is the manager's install guard for packages resolved
inside a graph. It does not cover the single-slot installers, whose selection is a
Dockerfile `ARG` and an authenticated payload, and one day is short for an agent
CLI whose failure mode is a broken interactive session.

## Decision

A **floating** selection is cooled by seven days. `script/build/npm-pin.sh` owns
the policy:

- `AGENT_VM_RELEASE_COOLDOWN_DAYS=7` is the reviewed value.
- `resolve_npm_version PACKAGE [TAG]` resolves the tag (empty means `latest`)
  through `select_cooldown_version`: the newest version at or below the tag's
  current value, in registry publish order, whose publish time is at most
  `now - 7 days`. The tag's value is included, so a release that is already old
  enough is selected unchanged.
- `npm_cooldown_version PACKAGE CEILING` is the same selection when the caller
  owns the ceiling. `agent-versions.sh` uses it for codex and claude, whose
  release channel (the GitHub release and the native channel) stays the ceiling;
  npm supplies only the publish dates. opencode, copilot, dsh, Pi, the bridge,
  the Antigravity provider and the OpenCode plugin resolve their npm tag directly.
- A stable ceiling restricts candidates to stable releases; a prerelease ceiling
  (`dsh`'s `latest`, for example) keeps its channel. Prerelease spellings never
  enter a stable selection.
- An explicit exact version is a reviewed selection and is not cooled. The
  upgrade scripts accept one, and the writers already authenticate it.
- **agy is exempt.** Google's per-architecture updater manifest names only the
  current release, and `internal/agywriter` refuses any version the manifest does
  not name (ADR 0012). A cooldown would require a second, unreviewed trust path.
  agy therefore continues to follow the manifest's release.
- A missing or unreadable publish time is not treated as old enough. If no
  candidate satisfies the cutoff, the resolution fails; the committed selection
  stays in place.

The date source is the npm registry's `time` document. It is used for ordering
and age only; the owning writer still authenticates the payload bytes from the
tool's real release channel, so a registry that names an unverifiable release
fails the publication rather than being adopted.

## Consequences

- A same-day release cannot be adopted implicitly by a maintenance run. A
  maintainer who needs it must pin the exact version deliberately, which leaves a
  reviewed diff.
- A security fix waits up to seven days on the floating path. That is the
  accepted cost of the soak; the explicit exact-version path is the escape hatch.
- The selection is one commit behind "latest" by design. `agent-versions.sh`
  reports every resolved channel value and the cooled selection it staged, so
  the gap is visible in the run and in the diff.
- A registry date query is now part of every floating bump and can fail the run.
  It fails closed, before any staging.
- agy keeps moving to the manifest's release. The exemption is visible in
  `--help`, the script header and the policy, not hidden in a conditional.
- The cooldown is a selection policy, not a build input. Ordinary builds still
  consume committed exact pins and never query a registry.

## Alternatives rejected

- **No cooldown (status quo).** The bumpers are explicit developer steps, so a
  fresh release is a deliberate choice in principle; in practice a maintenance
  run picks whatever `latest` is at that moment, with no soak.
- **Cooldown only in pnpm.** `minimumReleaseAge` already exists, but it governs
  graph resolution; it cannot delay a Dockerfile `ARG` or a checksum-pinned
  standalone payload.
- **Cooldown inside each writer.** The codex, claude and agy writers verify
  bytes for a version they are given. Teaching each one to pick a version would
  duplicate the policy and put selection next to authentication.
- **A calendar pin (for example "the first release of each month").** It adds a
  second schedule to maintain and can still select a release published minutes
  earlier when the month turns.

## References

- [image input policy](../image-input-policy.md#release-cooldown)
- [CONTRIBUTING: selection ownership and maintenance](../../CONTRIBUTING.md#selection-ownership-and-maintenance)
- [ADR 0012](0012-agy-hash-only-artifact-pin.md) (the agy exemption)
- [ADR 0009](0009-codex-payload-pins.md) (Codex payloads the cooled selection
  must still authenticate)
