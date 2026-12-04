# examples/layers/roc-dev — Roc app development custom boot image.
#
# Build it, import it, and select it to build, check, test, format and run Roc
# apps inside the microVM (there is no launcher-side layering, #259):
#
#   agent-vm image build --builder NAME \
#     --build-arg BASE_IMAGE=ghcr.io/gregwebs/agent-vm-standard@sha256:04701db70ef6c2c75078ca39a85ce4b4c15b04cacfea47836c2e5d113c4d42de \
#     --tag agent-vm-roc-dev:dev examples/layers/roc-dev
#   agent-vm --image agent-vm-roc-dev:dev claude
#
# NAME is any host daemon-backed buildx builder that supports `RUN --network=none`
# and bind mounts. This repository selects no builder, so the name is the caller's.
#
# It provides the pinned Roc compiler: one statically linked `roc` that builds,
# runs, checks, tests, formats and documents Roc code, links with its built-in
# lld, and serves the `roc experimental-lsp` language server. It is for *app*
# development: authoring a platform needs a Zig or Rust host toolchain, which this
# layer does not install. See examples/layers/README.md ("Roc development") and
# agent-vm's docs/adr/0035-consume-user-owned-boot-images.md.
#
# The two steps that need real shell live as standalone, independently runnable
# scripts beside this file and are bind-mounted in at build time: install-roc.sh
# and verify-toolchain.sh. One further path is a build-only input, mounted
# read-only for the verifier and never copied into the image: data/smoke/, the
# module the verifier formats, checks and tests, and the language server's
# reviewed initialize response. This layer installs and runs no Python (owner
# ruling G8b) and needs no apt package: the parent already carries curl, and roc
# needs no system library.
#
# The `ARG BASE_IMAGE`/`FROM ${BASE_IMAGE}` pair lets `--build-arg BASE_IMAGE=…`
# retarget the build, `ENV PATH` stays additive (`PATH=<new>:${PATH}`) so the
# base's directories are never dropped, and no ENTRYPOINT or CMD is set: agentd
# execs the agent directly.

ARG BASE_IMAGE=ghcr.io/gregwebs/agent-vm-standard@sha256:04701db70ef6c2c75078ca39a85ce4b4c15b04cacfea47836c2e5d113c4d42de
FROM ${BASE_IMAGE}

# Runtime network requests (ADR 0014): none of roc's own. The binary names no
# host; it downloads a platform or package only from the URL a project's `app`
# header names (today GitHub release assets on github.com, redirected to
# release-assets.githubusercontent.com). A host the user's project chooses is not
# a network request (CONTEXT.md), and declaring GitHub here would claim far more
# than roc needs. examples/layers/README.md names those hosts for users.
LABEL org.agent-vm.network-requests.image.roc-dev=""

# Pins: the release tag and the SHA-256 of each per-architecture tarball. The
# release is immutable on GitHub and carries a GitHub release attestation over
# every asset's digest, which a build cannot check offline; the maintainer checks
# it with `gh release verify-asset` when moving these values (README, "Bumping the
# Roc pin"), and install-roc.sh checks the digest recorded here before it
# extracts anything. A bumped version left beside a stale digest therefore fails
# the build. Move all three values together.
ARG ROC_VERSION=0.1.0
ARG ROC_AMD64_SHA256=40f3e43f762dbf18597201739a6f645badcd05edbf9ea353805c5453a9336cfd
ARG ROC_ARM64_SHA256=635c38a0128fdc77cfe4f225ecd2e213e24f04fe65e3ccbafea5ca20e041d01f

# roc goes to /opt/roc/bin/roc, root-owned and read-only for the arbitrary
# non-root guest uid (ADR-0001), with the release's LICENSE and legal_details
# beside it.
RUN --mount=type=bind,source=install-roc.sh,target=/tmp/install-roc.sh,ro \
    bash /tmp/install-roc.sh

# PATH stays additive: the base's entries are preserved via ${PATH}. No other roc
# setting is exported: the package and platform cache stays in the guest's own
# writable, persistent $HOME/.cache/roc, so a second launch reuses a platform
# the first one downloaded.
ENV PATH=/opt/roc/bin:${PATH}

# Post-install sanity with no network at all: the installed paths' owners and
# modes, then `roc` as the guest PATH resolves it formatting, checking and
# testing a committed module and answering a language-server initialize and
# shutdown with exactly the reviewed responses. The verifier bundle is mounted
# read-only for this step and nothing is copied into the image.
RUN --network=none \
    --mount=type=bind,source=verify-toolchain.sh,target=/run/roc-verify/verify-toolchain.sh,ro \
    --mount=type=bind,source=data/smoke,target=/run/roc-verify/data/smoke,ro \
    /bin/bash /run/roc-verify/verify-toolchain.sh
