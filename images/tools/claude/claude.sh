#!/bin/sh
# agent-vm's stable `claude` agent wrapper. The pinned native Claude Code binary
# stays at /opt/agent/.local/bin/claude (ADR 0013); this wrapper sits ahead of it
# on PATH at /opt/agent-vm/bin/claude.
#
# The image installs the Claude LSP plugins into /opt/agent/.claude/plugins at
# build time, but the launcher symlinks /root/.claude -> /agent-vm-state/claude for
# persistence, which shadows the baked tree. On every invocation the wrapper
# seeds the plugins stash into the persistent state dir once, and merges the
# seed settings defaults into state settings.json while preserving user values.
#
# Best-effort: no state is written at build time or outside agent-vm, when the
# state parent directory is absent, and no failure prevents exec of the native
# binary. The non-`-p` mkdir claims the plugins directory atomically so a
# concurrent first invocation skips seeding. The settings merge is atomic via a
# sibling temp+rename, preserves the original mode, ends with a newline, leaves
# unparseable or non-object settings untouched, and rejects non-object values of
# the merged keys.
set -eu

CLAUDE_BIN="${AGENT_VM_CLAUDE_BIN:-/opt/agent/.local/bin/claude}"
SEED_DIR="${AGENT_VM_CLAUDE_SEED_DIR:-/opt/agent-vm/claude-seed}"
STATE_DIR="${AGENT_VM_CLAUDE_STATE_DIR:-/agent-vm-state/claude}"

if [ -d "$(dirname "$STATE_DIR")" ] && [ ! -e "$STATE_DIR/plugins" ] && [ -d "$SEED_DIR/plugins" ] \
    && mkdir -p "$STATE_DIR" 2>/dev/null && mkdir "$STATE_DIR/plugins" 2>/dev/null; then
    if cp -a "$SEED_DIR/plugins/." "$STATE_DIR/plugins/" 2>/dev/null \
        && [ -f "$SEED_DIR/settings.json" ] && command -v node >/dev/null 2>&1; then
        # shellcheck disable=SC2016  # the JS must reach node verbatim, not expand here
        node -e '
const fs = require("fs");
// With `node -e CODE a b`, user args start at argv[1] (no script path slot).
const [, statePath, seedPath] = process.argv;
const isObject = v => typeof v === "object" && v !== null && !Array.isArray(v);
const KEYS = ["enabledPlugins", "extraKnownMarketplaces"];
const read = path => {
  let value;
  try { value = JSON.parse(fs.readFileSync(path, "utf8")); }
  catch (e) { process.exit(0); }              // unparseable: leave it alone
  if (!isObject(value)) process.exit(0);      // unexpected shape: leave it alone
  return value;
};
const seed = read(seedPath);
const exists = fs.existsSync(statePath);
const st = exists ? read(statePath) : {};
for (const k of KEYS) {
  if ((st[k] !== undefined && !isObject(st[k])) || (seed[k] !== undefined && !isObject(seed[k]))) process.exit(0);
}
for (const k of KEYS) st[k] = Object.assign({}, seed[k] || {}, st[k] || {});
// Sibling temp+rename is atomic within a directory and carries the original
// mode. The temp name is per-process and removed on a failed write so a
// persistent failure cannot leave a stale sibling behind.
const tmp = statePath + ".agent-vm." + process.pid + ".tmp";
const mode = exists ? fs.statSync(statePath).mode & 0o777 : undefined;
try {
  fs.writeFileSync(tmp, JSON.stringify(st, null, 2) + "\n");
  if (mode !== undefined) fs.chmodSync(tmp, mode);
  fs.renameSync(tmp, statePath);
} catch (e) {
  try { fs.unlinkSync(tmp); } catch (unlinkError) {}
  process.exit(0);
}
' "$STATE_DIR/settings.json" "$SEED_DIR/settings.json" 2>/dev/null || true
    fi
fi

exec "$CLAUDE_BIN" "$@"
