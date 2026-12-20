#!/usr/bin/env bash
# Offline pin/linkage controls; fixture hashes change, production has no bypass.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
. "$ROOT/script/test/file-mode.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/tree/script/release" "$work/fixtures"
cp "$ROOT/script/release/install-ci-msb.sh" "$work/tree/script/release/"
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
set -euo pipefail
url= target=
while [ "\$#" -gt 0 ]; do
    case "\$1" in
        https://*) url=\$1 ;;
        -o) shift; target=\$1 ;;
    esac
    shift
done
printf '%s\n' "\$url" >> "$work/urls"
[ -f "$work/fixtures/\${url##*/}" ] || exit 22
cp "$work/fixtures/\${url##*/}" "\$target"
SH
cat > "$work/bin/uname" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "${FAKE_ARCH:-x86_64}"
SH
cat > "$work/bin/ldd" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "${FAKE_LDD:-libc.so.6 => /lib/libc.so.6}"
exit "${FAKE_LDD_STATUS:-0}"
SH
chmod +x "$work/bin/"*
export PATH="$work/bin:$PATH"
fail() { echo "runtime regression: $*" >&2; exit 1; }
# The mode read is forced through the BSD stat dialect on every host, which is the
# shape that used to stop this suite on macOS. The stub goes on PATH for that read
# alone, so the installer under test never inherits it.
REAL_STAT="$(command -v stat)"
install_file_mode_stat_shim "$work/bsd-stat"
msb_mode_is_755() { # $1 = path, $2 = directory that holds the forced BSD stat
    local mode
    mode=$(REAL_STAT="$REAL_STAT" FILE_MODE_STAT_SHAPE=bsd PATH="$2:$PATH" file_mode "$1") ||
        fail "cannot read the mode of $1"
    [ "$mode" = 755 ]
}
for number in 1 2 3 4 5 6 7 8; do
    case_dir="$work/case-$number"
    mkdir -p "$case_dir/tmp"
    rm -f "$work/urls"
    version=0.7.7
    [ "$number" != 4 ] || version=0.7.6
    printf '#!/bin/sh\necho "msb %s"\n' "$version" > "$work/fixtures/msb-linux-x86_64"
    printf firmware > "$work/fixtures/libkrunfw-linux-x86_64.so"
    jq --arg msb "$(sha256sum "$work/fixtures/msb-linux-x86_64" | cut -d ' ' -f 1)" \
       --arg fw "$(sha256sum "$work/fixtures/libkrunfw-linux-x86_64.so" | cut -d ' ' -f 1)" \
       '.msb_linux_amd64_sha256=$msb | .libkrunfw_linux_amd64_sha256=$fw' \
       "$ROOT/script/release/tool-pins.json" > "$work/tree/script/release/tool-pins.json"
    case "$number" in
        2) echo corrupt >> "$work/fixtures/msb-linux-x86_64" ;;
        3) echo corrupt >> "$work/fixtures/libkrunfw-linux-x86_64.so" ;;
    esac
    status=0
    (export GITHUB_ACTIONS=true RUNNER_OS=Linux RUNNER_TEMP="$case_dir/tmp" GITHUB_OUTPUT="$case_dir/out"
     unset FAKE_ARCH FAKE_LDD FAKE_LDD_STATUS
     case "$number" in
         5) export FAKE_LDD='libkrun.so.1 => /opt/libkrun.so.1' ;;
         6) unset GITHUB_ACTIONS ;;
         7) export FAKE_ARCH=aarch64 ;;
         8) export FAKE_LDD='ldd: dependency inspection failed' FAKE_LDD_STATUS=1 ;;
     esac
     bash "$work/tree/script/release/install-ci-msb.sh") > "$case_dir/log" 2>&1 || status=$?
    if [ "$number" = 1 ]; then
        [ "$status" = 0 ] || fail 'valid pins rejected'
        [ "$(wc -l < "$case_dir/out" | tr -d ' ')" = 4 ] || fail 'output count'
        dir=$(sed -n 's/^dir=//p' "$case_dir/out")
        {
            echo "msb=$dir/bin/msb"
            echo "libkrunfw=$dir/lib/libkrunfw.so.5.6.1"
            echo 'libkrun_version=msb_krun 0.1.40 (statically linked into microsandbox v0.7.7)'
            echo "dir=$dir"
        } > "$case_dir/expected"
        cmp "$case_dir/expected" "$case_dir/out" || fail 'output declaration'
        msb_mode_is_755 "$dir/bin/msb" "$work/bsd-stat" || fail 'msb mode'
        printf '%s\n' \
            'https://github.com/superradcompany/microsandbox/releases/download/v0.7.7/msb-linux-x86_64' \
            'https://github.com/superradcompany/microsandbox/releases/download/v0.7.7/libkrunfw-linux-x86_64.so' \
            > "$case_dir/expected-urls"
        cmp "$case_dir/expected-urls" "$work/urls" || fail 'unexpected fetch origin/version'
    else
        [ "$status" != 0 ] || fail "case $number unexpectedly passed"
        [ ! -s "$case_dir/out" ] || fail "case $number published outputs"
        case "$number" in
            5|8)
                if [ "$number" = 5 ]; then
                    linkage='libkrun.so.1 => /opt/libkrun.so.1'
                else
                    linkage='ldd: dependency inspection failed'
                fi
                grep -Fq "$linkage" "$case_dir/log" || fail 'failed linkage missing from console'
                grep -Fq 'msb-linux-x86_64 sha256:' "$case_dir/log" || fail 'msb provenance missing from console'
                grep -Fq 'libkrunfw-linux-x86_64.so sha256:' "$case_dir/log" || fail 'firmware provenance missing from console'
                ;;
            6|7) [ ! -e "$work/urls" ] || fail 'guard attempted network' ;;
        esac
    fi
    echo "runtime case $number passed"
done
# The guard has to reject a mode that is really on disk, so the control ships one.
mkdir -p "$work/mutant/bin"
printf '#!/bin/sh\n' > "$work/mutant/bin/msb"
chmod 0644 "$work/mutant/bin/msb"
if msb_mode_is_755 "$work/mutant/bin/msb" "$work/bsd-stat"; then
    fail 'msb mode guard accepted 0644'
fi
echo 'ci boot runtime rejected an msb with mode 644'
# The helper's own control, including the failure that broke the suite: a stat
# that prints a filesystem block for `-f` and THEN fails must contribute nothing
# to the mode. Each dialect is forced through the stub, so every control runs on
# every host instead of only where that stat ships.
file_mode_dir="$work/file-mode"
mkdir -p "$file_mode_dir/bin"
: >"$file_mode_dir/probe"
chmod 0640 "$file_mode_dir/probe"
mode=$(file_mode "$file_mode_dir/probe") || fail 'file_mode cannot read a readable path'
[ "$mode" = 640 ] || fail "file_mode returned '$mode', expected 640"
[ "$(printf '%s\n' "$mode" | grep -c .)" = 1 ] ||
    fail "file_mode returned a multi-line mode: '$mode'"
cp "$file_mode_dir/probe" "$file_mode_dir/copy"
chmod "$mode" "$file_mode_dir/copy" || fail "file_mode returned a mode chmod rejects: '$mode'"
echo '  ok: file_mode returns one octal mode that chmod accepts'
for shape in bsd gnu; do
    install_file_mode_stat_shim "$file_mode_dir/bin/$shape"
    mode=$(REAL_STAT="$REAL_STAT" FILE_MODE_STAT_SHAPE="$shape" \
        PATH="$file_mode_dir/bin/$shape:$PATH" file_mode "$file_mode_dir/probe") ||
        fail "file_mode cannot read a mode through the $shape stat dialect"
    case "$mode" in
        [0-7][0-7][0-7] | [0-7][0-7][0-7][0-7]) ;;
        *) fail "the $shape stat dialect produced a contaminated mode: '$mode'" ;;
    esac
    [ "$mode" = 640 ] || fail "file_mode returned '$mode' through the $shape stat dialect"
    echo "  ok: file_mode reads the mode through the $shape stat dialect"
done
install_file_mode_stat_shim "$file_mode_dir/bin/none"
if mode=$(REAL_STAT="$REAL_STAT" FILE_MODE_STAT_SHAPE=none \
    PATH="$file_mode_dir/bin/none:$PATH" file_mode "$file_mode_dir/probe"); then
    fail 'file_mode reported success when neither stat dialect works'
fi
[ -z "$mode" ] || fail "file_mode printed '$mode' while failing"
echo '  ok: file_mode reports a failed read as a status, not as an empty mode'
echo 'ci boot runtime controls passed'
