#!/usr/bin/env bash
# Deterministic agent-wrapper seeding, independent of optional marketplace success.
set -euo pipefail
[ "$#" -eq 1 ] || { echo "usage: $0 STANDARD_IMAGE" >&2; exit 2; }
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
name="agent-vm-seeds-$$"
trap 'if docker container inspect "$name" >/dev/null 2>&1; then docker rm -f "$name" >/dev/null; fi' EXIT
# shellcheck disable=SC2016 # variables belong to the disposable container
python3 "$ROOT/script/test/host-watchdog.py" 180 docker run --rm --name "$name" \
    --network none --tmpfs /home:rw,exec "$1" bash -c '
set -euo pipefail
test ! -e /opt/agent-vm/seed.d
test "$(stat -c %a /opt/agent-vm/bin/claude)" = 755
test "$(stat -c %a /usr/local/bin/pi)" = 755
test "$(command -v claude)" = /opt/agent-vm/bin/claude
test "$(command -v pi)" = /usr/local/bin/pi
test ! -e /agent-vm-state
test -r /opt/agent-vm/pi-extensions/guest-credential-warning.js
# Finished image and root absent-state: neither wrapper may create state.
HOME=/tmp claude --version >/dev/null
test ! -e /agent-vm-state
HOME=/tmp pi --version >/dev/null
test ! -e /agent-vm-state
# Replace optional download results only in this throwaway container.
rm -rf /opt/agent-vm/claude-seed
mkdir -p /opt/agent-vm/claude-seed/plugins /agent-vm-state/{claude,pi} /home/user
printf synthetic > /opt/agent-vm/claude-seed/plugins/fixture
printf "%s\n" "{\"enabledPlugins\":{\"seed\":true,\"user\":false},\"extraKnownMarketplaces\":{\"seed\":{\"source\":\"fixture\"}}}" > /opt/agent-vm/claude-seed/settings.json
printf "%s\n" "{\"enabledPlugins\":{\"user\":true},\"keep\":42}" > /agent-vm-state/claude/settings.json
chmod -R a+rX /opt/agent-vm/claude-seed
ln -s /agent-vm-state/claude /home/user/.claude
ln -s /agent-vm-state/pi /home/user/.pi
chown -R 12345:23456 /agent-vm-state /home/user
setpriv --reuid=12345 --regid=23456 --clear-groups env HOME=/home/user bash -c '\''
set -euo pipefail
claude_out=$(claude --version)
test -n "$claude_out"
pi_out=$(pi --version)
test -n "$pi_out"
cmp /opt/agent-vm/claude-seed/plugins/fixture /agent-vm-state/claude/plugins/fixture
jq -e ".keep == 42 and .enabledPlugins.user == true and .enabledPlugins.seed == true and .extraKnownMarketplaces.seed.source == \"fixture\"" /agent-vm-state/claude/settings.json
printf "\n" >/tmp/nl
tail -c 1 /agent-vm-state/claude/settings.json | cmp -s - /tmp/nl
jq -e ".provider == {\"pathToClaudeCodeExecutable\":\"/opt/agent/.local/bin/claude\"} and (keys == [\"provider\"])" /agent-vm-state/pi/agent/claude-bridge.json
tail -c 1 /agent-vm-state/pi/agent/claude-bridge.json | cmp -s - /tmp/nl
cp /agent-vm-state/claude/settings.json /tmp/claude-before
cp /agent-vm-state/pi/agent/claude-bridge.json /tmp/pi-before
find /agent-vm-state/claude/plugins -exec ls -ld {} + >/tmp/plugins-before
claude --version >/dev/null
pi --version >/dev/null
cmp /tmp/claude-before /agent-vm-state/claude/settings.json
cmp /tmp/pi-before /agent-vm-state/pi/agent/claude-bridge.json
find /agent-vm-state/claude/plugins -exec ls -ld {} + | cmp - /tmp/plugins-before
rm /agent-vm-state/pi/agent/claude-bridge.json
AGENT_VM_PI_NO_BRIDGE=1 pi --version >/dev/null
test ! -e /agent-vm-state/pi/agent/claude-bridge.json
'\''
rm -rf /agent-vm-state
rm -f /home/user/.claude /home/user/.pi
setpriv --reuid=12345 --regid=23456 --clear-groups env HOME=/home/user bash -c '\''
set -euo pipefail
claude --version >/dev/null
pi --version >/dev/null
test ! -e /agent-vm-state
'\''
'
echo 'Claude/Pi agent wrapper seeding controls passed'
