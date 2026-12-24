#!/usr/bin/env bash
# Host build-CA boundary (#95): the real installer, real hashes and base64.
#
# apt-get, update-ca-certificates and openssl are stubs because the suite runs on
# a maintainer host; the certificate bytes, SHA-256 comparison, PEM structure
# rules, migration tripwire and stamp/trust writes are the production ones.
# BUILD_CA_TRUST_DIR, AGENT_VM_BASE_STAMP_DIR and APT_LISTS_DIR keep every write
# inside this invocation's scratch directory.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
INSTALLER="$ROOT/images/install-build-ca.sh"
CERT="$ROOT/script/test/fixtures/build-ca/host-ca.pem"
work=$(mktemp -d "${TMPDIR:-/tmp}/install-build-ca.XXXXXX")
trap 'rm -rf "$work"' EXIT

fail() {
    echo "FAIL: $*" >&2
    exit 1
}
command -v sha256sum >/dev/null || fail 'sha256sum required (GNU coreutils)'
hash=$(sha256sum "$CERT" | cut -d ' ' -f1)

mkdir "$work/bin"
cat >"$work/bin/apt-get" <<'STUB'
#!/usr/bin/env bash
printf 'apt-get %s\n' "$*" >>"$LOG"
STUB
cat >"$work/bin/update-ca-certificates" <<'STUB'
#!/usr/bin/env bash
printf 'update-ca-certificates %s\n' "$*" >>"$LOG"
STUB
cat >"$work/bin/openssl" <<'STUB'
#!/usr/bin/env bash
printf 'openssl %s\n' "$*" >>"$LOG"
[ "${OPENSSL_FAIL:-}" != 1 ] || exit 1
STUB
chmod 0755 "$work/bin/apt-get" "$work/bin/update-ca-certificates" "$work/bin/openssl"

# The reviewed case roster, `kind|label`, sorted: the only record of how many
# cases this suite has and what each one proves. There is deliberately no numeric
# total -- it would restate one of these rows, and unlike the rows it cannot say
# which case went missing (#340). A deleted case leaves its row here, a renamed
# one leaves two rows, and a case moved from `refuses` to `accepts` keeps its
# label but changes its kind, so all three are visible in the diff at the tail.
#
# The five `invalid hash` rows are written out, not generated from the value list
# the cases iterate: a roster built from that list would move with it, so deleting
# a value would vouch for its own deletion.
roster=$work/roster
cat >"$roster" <<'ROWS'
accept|matching reviewed certificate
accept|no secret and no hash trusts nothing
accept|no secret over an existing stamp
refuse|a non-lists APT_LISTS_DIR is refused before any write
refuse|certificate bundle
refuse|hash with an empty secret
refuse|hash without a secret
refuse|invalid hash 000000000000000000000000000000000000000000000000000000000000000
refuse|invalid hash 00000000000000000000000000000000000000000000000000000000000000000
refuse|invalid hash 12345
refuse|invalid hash ABCDEF0000000000000000000000000000000000000000000000000000000000
refuse|invalid hash g000000000000000000000000000000000000000000000000000000000000000
refuse|malformed PEM
refuse|mismatched certificate hash
refuse|non-base64 certificate body
refuse|openssl parse failure installs nothing
refuse|private key instead of a certificate
refuse|secret without a hash
refuse|text outside the certificate block
refuse|the migration tripwire rejects an empty legacy argument
refuse|the migration tripwire rejects any legacy value
usage|usage errors exit 2
ROWS
: >"$work/reported"

# Two absence counters because they measure a different unit than the roster: an
# `no_apt` or `no_trust_or_stamp` call deleted from a block that still runs leaves
# every reported row untouched, and only the count can say so.
NO_APT=0
NO_WRITES=0

# `expect` files each row here and prints its `ok:` line, after every check in the
# row's condition has held: a case that fails contributes no row, so a broken case
# cannot stand in for a deleted one. Rows are appended to a file rather than grown
# in an array because bash 3.2 (`/bin/bash` on macOS) treats `"${rows[@]}"` on an
# empty array as an unbound variable under `set -u`.
report() {
    local kind=$1 label=$2
    printf '%s|%s\n' "$kind" "$label" >>"$work/reported"
    echo "ok: $label"
}

# The only assertion choke point: a row is reported only when every check in its
# condition command holds. The condition is required, so deleting a check cannot
# leave an unconditional report behind.
expect() {
    local kind=$1 label=$2
    shift 2
    if "$@"; then
        report "$kind" "$label"
    else
        fail "$label: condition did not hold: $(cat "$case_dir/out" 2>/dev/null || true)"
    fi
}

# A sorted textual rather than numeric comparison: `-` is rostered only (a case
# that no longer runs), `+` is reported only (a case nobody reviewed).
check_roster() {
    local status=0
    LC_ALL=C sort "$roster" >"$work/roster.sorted"
    LC_ALL=C sort "$work/reported" >"$work/reported.sorted"
    diff -u -L roster "$work/roster.sorted" -L reported "$work/reported.sorted" \
        >"$work/roster.diff" || status=$?
    if [ "$status" != 0 ]; then
        cat "$work/roster.diff" >&2
        [ "$status" = 1 ] || fail "roster comparison: diff exited $status"
        fail "the cases that ran are not the roster (- rostered only, + reported only): \
$(wc -l <"$work/roster.sorted" | tr -d ' ') rostered rows, $(wc -l <"$work/reported.sorted" | tr -d ' ') reported rows"
    fi
}

case_dir='' trust='' stamp='' lists='' log='' secret=''
# Each case starts with no stamp directory and an empty trust directory, so a
# success branch has to create what it uses and a failure branch cannot inherit
# evidence from an earlier case.
fresh() {
    case_dir=$work/$1
    trust=$case_dir/trust
    stamp=$case_dir/stamp
    lists=$case_dir/lists
    log=$case_dir/calls.log
    secret=$case_dir/hostca.crt
    mkdir -p "$trust" "$lists"
    : >"$lists/lists-entry"
    : >"$log"
}
run() {
    PATH="$work/bin:$PATH" LOG="$log" BUILD_CA_TRUST_DIR="$trust" \
        AGENT_VM_BASE_STAMP_DIR="$stamp" APT_LISTS_DIR="$lists" \
        REMOVED_CA_SHIM_CACHEBUST=__removed_use_BUILD_CA_SHA256__ \
        bash "$INSTALLER" "$@" >"$case_dir/out" 2>&1
}
# The installer is run through `env` so a case can drop a variable entirely.
run_without_hash() {
    PATH="$work/bin:$PATH" LOG="$log" BUILD_CA_TRUST_DIR="$trust" \
        AGENT_VM_BASE_STAMP_DIR="$stamp" APT_LISTS_DIR="$lists" \
        bash "$INSTALLER" "$@" >"$case_dir/out" 2>&1
}
accept_ok() {
    run "$secret"
}
accept_with_hash() {
    BUILD_CA_SHA256=$1 run "$secret"
}
refuse_ok() {
    local needle=$1 status=0
    run "$secret" || status=$?
    [ "$status" = 1 ] && grep -Fq -- "$needle" "$case_dir/out"
}
refuse_absent_with_hash() {
    local hash=$1 needle=$2 status=0
    BUILD_CA_SHA256=$hash run "$secret" || status=$?
    [ "$status" = 1 ] && grep -Fq -- "$needle" "$case_dir/out" && no_apt && no_trust_or_stamp
}
no_apt() {
    NO_APT=$((NO_APT + 1))
    ! grep -q '^apt-get' "$log" && ! grep -q '^openssl' "$log"
}
no_trust_or_stamp() {
    NO_WRITES=$((NO_WRITES + 1))
    [ ! -e "$trust/agent-vm-build.crt" ] && [ ! -e "$stamp/build-ca-sha256" ]
}
no_secret_ok() {
    accept_ok && [ "$(cat "$stamp/build-ca-sha256")" = none ] && no_apt &&
        [ ! -e "$trust/agent-vm-build.crt" ]
}
no_secret_existing_ok() {
    accept_ok && [ "$(cat "$stamp/build-ca-sha256")" = none ]
}
matching_ok() {
    accept_with_hash "$hash" &&
        [ "$(cat "$stamp/build-ca-sha256")" = "sha256:$hash" ] &&
        cmp -s "$secret" "$trust/agent-vm-build.crt" &&
        [ -n "$(find "$trust/agent-vm-build.crt" -maxdepth 0 -type f -perm 0644)" ] &&
        grep -q '^apt-get update$' "$log" &&
        grep -q '^apt-get install -y --no-install-recommends ca-certificates$' "$log" &&
        grep -q "^openssl x509 -noout -in $secret$" "$log" &&
        grep -q '^update-ca-certificates' "$log" &&
        [ -z "$(ls -A "$lists")" ]
}
secret_without_hash_ok() {
    local status=0
    run_without_hash "$secret" || status=$?
    [ "$status" = 1 ] &&
        grep -Fq 'BUILD_CA_SHA256 is required with --secret id=hostca' "$case_dir/out" &&
        no_apt && no_trust_or_stamp
}
mismatch_extra_ok() {
    [ ! -e "$stamp" ]
}
openssl_failure_ok() {
    local status=0
    PATH="$work/bin:$PATH" LOG="$log" OPENSSL_FAIL=1 BUILD_CA_TRUST_DIR="$trust" \
        AGENT_VM_BASE_STAMP_DIR="$stamp" APT_LISTS_DIR="$lists" BUILD_CA_SHA256=$hash \
        bash "$INSTALLER" "$secret" >"$case_dir/out" 2>&1 || status=$?
    [ "$status" = 1 ] &&
        grep -Fq 'hostca is not a parseable X.509 certificate' "$case_dir/out" &&
        no_trust_or_stamp && [ ! -e "$trust/agent-vm-build.crt" ]
}
legacy_empty_ok() {
    local status=0
    PATH="$work/bin:$PATH" LOG="$log" BUILD_CA_TRUST_DIR="$trust" \
        AGENT_VM_BASE_STAMP_DIR="$stamp" APT_LISTS_DIR="$lists" BUILD_CA_SHA256=$hash \
        REMOVED_CA_SHIM_CACHEBUST='' bash "$INSTALLER" "$secret" >"$case_dir/out" 2>&1 || status=$?
    [ "$status" = 1 ] &&
        grep -Fq 'CA_SHIM_CACHEBUST was removed; use BUILD_CA_SHA256=' "$case_dir/out" &&
        no_apt && no_trust_or_stamp
}
legacy_nonempty_ok() {
    local status=0
    PATH="$work/bin:$PATH" LOG="$log" BUILD_CA_TRUST_DIR="$trust" \
        AGENT_VM_BASE_STAMP_DIR="$stamp" APT_LISTS_DIR="$lists" BUILD_CA_SHA256=$hash \
        REMOVED_CA_SHIM_CACHEBUST=$hash bash "$INSTALLER" "$secret" >"$case_dir/out" 2>&1 || status=$?
    [ "$status" = 1 ] &&
        grep -Fq 'CA_SHIM_CACHEBUST was removed; use BUILD_CA_SHA256=' "$case_dir/out" &&
        no_apt && no_trust_or_stamp
}
unsafe_lists_ok() {
    local status=0
    PATH="$work/bin:$PATH" LOG="$log" BUILD_CA_TRUST_DIR="$trust" \
        AGENT_VM_BASE_STAMP_DIR="$stamp" APT_LISTS_DIR="$case_dir" BUILD_CA_SHA256=$hash \
        bash "$INSTALLER" "$secret" >"$case_dir/out" 2>&1 || status=$?
    [ "$status" = 1 ] &&
        grep -Fq 'APT_LISTS_DIR must name an apt lists directory' "$case_dir/out" &&
        no_trust_or_stamp
}
usage_ok() {
    local status=0
    PATH="$work/bin:$PATH" LOG="$log" bash "$INSTALLER" >"$case_dir/out" 2>&1 || status=$?
    [ "$status" = 2 ] || return 1
    status=0
    PATH="$work/bin:$PATH" LOG="$log" bash "$INSTALLER" a b >"$case_dir/out" 2>&1 || status=$?
    [ "$status" = 2 ]
}

fresh no-secret
expect accept 'no secret and no hash trusts nothing' no_secret_ok

fresh no-secret-existing-stamp
mkdir -p "$stamp"
printf 'sha256:%s\n' "$hash" >"$stamp/build-ca-sha256"
expect accept 'no secret over an existing stamp' no_secret_existing_ok

fresh matching
cp "$CERT" "$secret"
expect accept 'matching reviewed certificate' matching_ok

fresh missing-secret
expect refuse 'hash without a secret' refuse_absent_with_hash "$hash" \
    'BUILD_CA_SHA256 set but no hostca secret supplied'

fresh empty-secret
: >"$secret"
expect refuse 'hash with an empty secret' refuse_absent_with_hash "$hash" \
    'BUILD_CA_SHA256 set but no hostca secret supplied'

fresh secret-without-hash
cp "$CERT" "$secret"
expect refuse 'secret without a hash' secret_without_hash_ok

for value in 12345 "$(printf '%063d' 0)" "$(printf '%065d' 0)" \
    "ABCDEF$(printf '%058d' 0)" "g$(printf '%063d' 0)"; do
    fresh "bad-hash-${#value}-$RANDOM"
    cp "$CERT" "$secret"
    expect refuse "invalid hash $value" refuse_absent_with_hash "$value" \
        'BUILD_CA_SHA256 must be 64 lowercase hexadecimal characters'
done

fresh mismatch
cp "$CERT" "$secret"
wrong=$(printf 'b%.0s' $(seq 1 64))
mismatch_ok() {
    refuse_absent_with_hash "$wrong" \
        "hostca secret is not the reviewed certificate: expected $wrong, got $hash" &&
        mismatch_extra_ok
}
expect refuse 'mismatched certificate hash' mismatch_ok

fresh not-a-certificate
printf 'this is not a certificate\n' >"$secret"
mismatched=$(sha256sum "$secret" | cut -d ' ' -f1)
expect refuse 'malformed PEM' refuse_absent_with_hash "$mismatched" \
    'hostca must contain exactly one PEM certificate and no private key'

fresh private-key
cat >"$secret" <<'PEM'
-----BEGIN PRIVATE KEY-----
MIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEAwA==
-----END PRIVATE KEY-----
PEM
keyhash=$(sha256sum "$secret" | cut -d ' ' -f1)
expect refuse 'private key instead of a certificate' refuse_absent_with_hash "$keyhash" \
    'hostca must contain exactly one PEM certificate and no private key'

fresh bundle
cat "$CERT" "$CERT" >"$secret"
bundlehash=$(sha256sum "$secret" | cut -d ' ' -f1)
expect refuse 'certificate bundle' refuse_absent_with_hash "$bundlehash" \
    'hostca must contain exactly one PEM certificate and no private key'

fresh bad-base64
sed '2s/^./*/' "$CERT" >"$secret"
badhash=$(sha256sum "$secret" | cut -d ' ' -f1)
expect refuse 'non-base64 certificate body' refuse_absent_with_hash "$badhash" \
    'hostca must contain exactly one PEM certificate and no private key'

fresh trailing-text
{ cat "$CERT"; printf 'trailing text\n'; } >"$secret"
trailinghash=$(sha256sum "$secret" | cut -d ' ' -f1)
expect refuse 'text outside the certificate block' refuse_absent_with_hash "$trailinghash" \
    'hostca must contain exactly one PEM certificate and no private key'

fresh openssl-failure
cp "$CERT" "$secret"
expect refuse 'openssl parse failure installs nothing' openssl_failure_ok

fresh legacy-empty
cp "$CERT" "$secret"
expect refuse 'the migration tripwire rejects an empty legacy argument' legacy_empty_ok

fresh legacy-nonempty
cp "$CERT" "$secret"
expect refuse 'the migration tripwire rejects any legacy value' legacy_nonempty_ok

fresh unsafe-lists-directory
cp "$CERT" "$secret"
expect refuse 'a non-lists APT_LISTS_DIR is refused before any write' unsafe_lists_ok

fresh usage
expect usage 'usage errors exit 2' usage_ok

check_roster

# The roster cannot see an absence call deleted from a block that still runs, so
# the two units that can are counted against the reviewed totals. The message does
# not restate the literal: one number, one place.
if [ "$NO_APT" != 17 ]; then
    fail "NO_APT: $NO_APT no-apt absences witnessed, not the reviewed count"
fi
if [ "$NO_WRITES" != 18 ]; then
    fail "NO_WRITES: $NO_WRITES no-write absences witnessed, not the reviewed count"
fi

echo 'install-build-ca: all cases passed'
