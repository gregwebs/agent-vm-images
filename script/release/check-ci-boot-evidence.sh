#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
exec /bin/bash "$ROOT/script/release/avm-release.sh" check-ci-boot-evidence "$@"
