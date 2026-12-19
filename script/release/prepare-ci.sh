#!/usr/bin/env bash
# Daemon reconfiguration is permitted only on fresh disposable CI, never operators.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
[ "${GITHUB_ACTIONS:-}" = true ] && [ "${RUNNER_OS:-}" = Linux ] || { echo 'disposable Linux Actions runner only' >&2; exit 1; }
release_bin=$(/bin/bash "$ROOT/script/release/avm-release.sh" --print-binary)
sudo "$release_bin" prepare-ci-daemon
timeout --kill-after=10s 120 sudo systemctl restart docker
