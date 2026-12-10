#!/usr/bin/env python3
"""The differential over the gopls *writer*: `avm-pin gopls-upgrade`, run through its
launcher `script/dev/upgrade-gopls.sh`, against the frozen shell writer that launcher
replaced (#253 step 7; step 8 moved the Go side onto the launcher; #254 deletes this file
with the oracle half).

The Go side is the path a maintainer runs: `/bin/bash <tree>/script/dev/upgrade-gopls.sh`,
whose only child is the fixture `avm-pin` the tree's PATH resolves. The launcher is part of
the subject, not scaffolding around it.

What is compared, and what the comparison can fail on. Per row, both writers run over the
same scratch checkout, built by one function from the same committed bytes, and the suite
records: the status; stdout and stderr; every path under the checkout with kind, mode and
sha256 (directories included, so an extra empty directory is visible); the run's own
scratch entries under a per-side TMPDIR, with the same metadata; and the module objects
each side asked the loopback proxy for. mtimes are compared only where a row names them
(the no-touch and `--check` rows, and D10's restore).

The comparison is a *declared expectation per side*, not one side against the other alone.
That is what makes self-control SC-1 possible: the same comparison runs again with a
do-nothing writer standing in for the Go side (the oracle's status for that row, no output,
no writes), and every row must fail it. A row a do-nothing run passes is not a row.

Normalization is narrow and declared, applied to text only -- never to published bytes:
the checkout root, TMPDIR, the three scratch prefixes and the proxy origin. Published bytes
are asserted to contain none of them. Diagnostics are parsed by a closed line classifier: a
line no entry claims is a failure, so a new engine line cannot pass as an unrelated
difference. Where the two engines' texts differ, a declared mapping entry relates them and
is counted, so an entry no row witnesses is red.

The oracle is a byte copy of `script/dev/upgrade-gopls.sh` at 3bf13cd plus the two Python
modules it imports (`fixtures/gopls-closure/oracle/`). Its sha256 is checked before every
patched run (SC-5), and each fault or pause patch is applied to the copy in the oracle's
scratch tree with an assertion that its anchor occurs exactly once: a patch that applied
twice or not at all is red, never tolerated.

Rows that pause mid-publication need a signal from outside the OS boundary, so the suite
runs the way the maintenance suite does: this process supervises an `--inside` child that
re-execs itself into the boundary and proves it from inside. Writers synchronise on a marker
file, never a timer: the pause patch (or the Go fixture seam) writes it, the suite delivers
the signal, and then releases whatever the run is blocked on.

The declared differences D1-D17 of the plan are the only permitted divergences, and each is
witnessed by the row the plan names. Everything here is test-only and dies with the
adapter in #254: nothing outside `script/test/` imports it.
"""
from __future__ import annotations

import argparse
import faulthandler
import hashlib
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time

sys.dont_write_bytecode = True
HERE = pathlib.Path(__file__).resolve().parent
FIXTURES = HERE / 'fixtures' / 'gopls-closure'
REPOSITORY_ROOT = HERE.parents[1]
sys.path.insert(0, str(FIXTURES))
# The OS boundary lives with the Rust fixtures, which #102 owns; appended, not prepended,
# because that directory also has a `fixture` module and this suite means its own.
sys.path.append(str(FIXTURES.parent / 'rust-toolchain'))

import confinement  # noqa: E402
import fixture as fixture_module  # noqa: E402
import scratch as scratch_module  # noqa: E402
import writer_tree as wt  # noqa: E402

Failures: list[str] = []
Passed = 0
# Progress is unbuffered even when the suite is started without `-u`: a stall has to name
# the row it is in.
try:
    sys.stdout.reconfigure(line_buffering=True)
    sys.stderr.reconfigure(line_buffering=True)
except (AttributeError, ValueError):  # pragma: no cover - a stream that cannot be told
    pass
# Floors (SC-4). The row count is frozen at the first green run: the plan's table names 31
# rows once R13a-g and R14a-e are counted separately.
ROW_COUNT = 31
MINIMUM_COMPARISONS = 38
MINIMUM_COMPARED_FILES = 6
MINIMUM_REQUESTS = 1
MINIMUM_CHILDREN = 1
# How long a row waits for the observation it synchronises on. This bounds a wait for a
# marker or a held request; it never bounds the writer itself, which is what ROW_DEADLINE
# and CASE_DEADLINE are for.
SYNC_BOUND = 180.0
# A row that has not produced its observation in this long fails, quoting the writer's own
# stdout/stderr and the proxy's request log. A suite that hangs reports nothing, and a hang
# over a failed row is worse than a red row. The environment may shorten them, which is how
# the deadline itself is demonstrated (see the commit that added it); a green run never
# needs to.
ROW_DEADLINE = float(os.environ.get('GOPLS_WRITER_PARITY_ROW_DEADLINE') or 900.0)
# One writer invocation inside a row.
CASE_DEADLINE = float(os.environ.get('GOPLS_WRITER_PARITY_CASE_DEADLINE') or 300.0)
# How long a drain thread is given to hand over the tail of a stream before the suite stops
# waiting for it. A descendant that outlives its writer holds the pipe open; the row must not.
DRAIN_GRACE = 5.0
# Set by `--only`: the rows to run, by name (`R01`, `01`). The full run is the only gate.
ONLY: tuple[str, ...] = ()
# The last run in which a second implementation still existed. Both constants are fixed on
# purpose: moving them would claim a comparison that can no longer happen.
VERIFIED_ON = '2026-12-10'
VERIFIED_AT = '26c0950'
FROZEN = FIXTURES / 'frozen-writer.json'
FROZEN_SUMMARY = (f'frozen: claims about the Go programs, last compared with a second '
                  f'implementation on {VERIFIED_ON} ({VERIFIED_AT})')
# `frozen-writer.json`: what the Go writer observed while the comparison was still live.
# The committed suite only reads it; it was written once by a throwaway local patch.
FROZEN_DOCUMENT: dict = {}

DATA = wt.DATA
DOCKERFILE = wt.DOCKERFILE
# The declared writer files: the only paths the two sides' trees may differ in. Everything
# else is built from the same committed bytes and compared by SC-6 before each row.
WRITER_FILES = (wt.WRITER, wt.STAGER, wt.MODEL, wt.AVM_PIN_SH)
# The scratch prefixes a run may create in its own TMPDIR.
SCRATCH_PREFIXES = ('upgrade-gopls.', 'gopls-closure-proposal.')
# SC-5: the oracle is the frozen file, not whatever the checkout holds now.
ORACLE_DIGESTS = {
    'upgrade-gopls.sh':
        '7961aee3998622024a81b560452f31d9efd5974f3ae5eaffd0897af0da8227dd',
    'gopls-closure-update.py':
        '06c94ed470ccb1d1e2111474e87584d6786afe12739decb8c207f9058cb34483',
    'gopls_closure.py':
        'd90e43da9148daca2a0923157f7212bdd74c5f2d8d7037beb25e875353a2f0af',
}
# The six published destinations, in the order both writers print them.
DESTINATIONS = (f'{DATA}/go.mod', f'{DATA}/go.sum', f'{DATA}/pin.json',
                f'{DATA}/gopls.go.mod', f'{DATA}/THIRD_PARTY_LICENSES', DOCKERFILE)
REVIEW = ('--review-determination', fixture_module.REVIEWED_ON,
          '--reviewer', fixture_module.REVIEWER)
PUBLISHED_MODES = {relative: 0o644 for relative in DESTINATIONS}
# The five destinations a first adoption *creates*; the Dockerfile already exists, so a
# `cp` over it keeps its mode whatever the umask (D14).
CREATED = tuple(relative for relative in DESTINATIONS if relative != DOCKERFILE)


def progress(text: str) -> None:
    """A line about where the suite is. Always flushed, never a check."""
    print(text, flush=True)


def dump_row_state(label: str, *, process=None, oracle=None, go=None,
                   requests=None) -> None:
    """What a row that ran out of time produced: its output, not a wait."""
    progress(f'--- deadline: {label} produced no observation in time')
    for name, observed in (('oracle', oracle), ('go', go)):
        if observed is None:
            continue
        progress(f'--- {label} {name} status={observed.status!r} '
                 f'stdout={observed.stdout[-2000:]!r} stderr={observed.stderr[-2000:]!r}')
    if process is not None:
        progress(f'--- {label} returncode={process.poll()!r} pid={process.pid}')
    if requests is not None:
        progress(f'--- {label} proxy requests: {list(requests)[:20]}')


def check(name: str, condition: bool, detail: str = '') -> bool:
    global Passed
    if condition:
        Passed += 1
        return True
    Failures.append(f'{name}: {detail}' if detail else name)
    return False


# --- the oracle identity and its patches ------------------------------------

def oracle_identity() -> None:
    for name, expected in ORACLE_DIGESTS.items():
        path = wt.ORACLE / name
        raw = path.read_bytes() if path.is_file() else b''
        check(f'the oracle copy of {name} is the frozen file',
              hashlib.sha256(raw).hexdigest() == expected, f'{path}: {len(raw)} bytes')


class PatchError(RuntimeError):
    """A fault or pause patch did not apply exactly once."""


def replace_once(source: str, old: str, new: str, label: str) -> str:
    """Replace one anchor, asserting it occurs exactly once.

    A patch whose anchor is missing did not apply; one whose anchor repeats applied to more
    sites than the row describes. Both are red, never tolerated.
    """
    count = source.count(old)
    if count != 1:
        raise PatchError(f'{label}: the anchor occurs {count} times, not once')
    return source.replace(old, new, 1)


# How a pause blocks: it writes the marker, says on stderr that it is paused, then reads
# one line from a FIFO the suite holds open read-write. No timer decides when the run
# continues -- the release does -- and the read cannot be lost to the signal, because it is
# the shell, not the suite, that waits.
#
# The pause line is the patch's own, not bash's: the same signal interrupts the oracle's
# `read` and the Go seam, but only bash 3.2 (macOS) reports the interrupted builtin
# (`line 39: …/pause.fifo: Interrupted system call`) while bash 5 (Linux) restarts the read
# and says nothing. A pause observed in one shell's vocabulary would make these rows a
# statement about the shell, so the observation is printed by the patch, and the shell's own
# diagnostic joins NOISE below.
PAUSE_BODY = (': > "${FIXTURE_PAUSE_MARKER:?}"\n'
              '            printf \'pause observed: %s\\n\' "${FIXTURE_PAUSE_FIFO:?}" >&2\n'
              '            read -r _ < "${FIXTURE_PAUSE_FIFO:?}"\n')


def patch_pause_after_backup(source: str) -> str:
    """Pause after backup number two, before `.complete`."""
    old = ('            if ! cp -p "${dests[$i]}" "$backup_dir/.tmp$i" || '
           '! mv -f "$backup_dir/.tmp$i" "$backup_dir/$i"; then')
    new = ('            if [ "$i" -eq 2 ]; then\n            ' + PAUSE_BODY +
           '            fi\n' + old)
    return replace_once(source, old, new, 'pause-after-backup-2')


def patch_pause_after_copy(source: str) -> str:
    """Pause after the copy of destination index two, before index three."""
    old = ('    for i in "${!srcs[@]}"; do\n'
           '        if ! cp "${srcs[$i]}" "${dests[$i]}"; then')
    new = ('    for i in "${!srcs[@]}"; do\n'
           '        if [ "$i" -eq 3 ]; then\n            ' + PAUSE_BODY +
           '        fi\n'
           '        if ! cp "${srcs[$i]}" "${dests[$i]}"; then')
    return replace_once(source, old, new, 'pause-after-copy-2')


def patch_pause_after_published(source: str) -> str:
    """Pause between `published=1` and the outcome."""
    old = 'published=1\ncase "$status" in'
    new = 'published=1\n' + PAUSE_BODY + 'case "$status" in'
    return replace_once(source, old, new, 'pause-after-published')


def patch_pause_after_decided(source: str) -> str:
    """Pause after `decided=1`, before the success report."""
    old = 'decided=1\npublishing=0'
    new = 'decided=1\n' + PAUSE_BODY + 'publishing=0'
    return replace_once(source, old, new, 'pause-after-decided')


def patch_fail_last_destination(source: str) -> str:
    """Fail the publication copy of the last destination."""
    old = 'if ! cp "${srcs[$i]}" "${dests[$i]}"; then'
    new = ('if [ $i -eq $(( ${#srcs[@]} - 1 )) ] || '
           '! cp "${srcs[$i]}" "${dests[$i]}"; then')
    return replace_once(source, old, new, 'fail-last-destination')


# The destination index a truncating fault hits. The plan's rows name index 3, the same
# index the Go fixture's `fail-write=3` names, so both sides write partial bytes to the
# same file and the restore has the same work to do.
TRUNCATE_INDEX = 3


def patch_truncate_then_fail(source: str) -> str:
    """Write partial bytes to destination 3, then fail, so a restore has work to do."""
    old = 'if ! cp "${srcs[$i]}" "${dests[$i]}"; then'
    new = ('if [ $i -eq ' + str(TRUNCATE_INDEX) + ' ]; then\n'
           '            head -c 9 "${srcs[$i]}" > "${dests[$i]}"\n'
           '        fi\n'
           '        if [ $i -eq ' + str(TRUNCATE_INDEX) + ' ] || '
           '! cp "${srcs[$i]}" "${dests[$i]}"; then')
    return replace_once(source, old, new, 'truncate-then-fail')


def patch_pause_before_cleanup(source: str) -> str:
    """Pause in `on_exit`, after the outcome is settled and before the scratch is removed.

    This is the window R13f and R13g observe: the commit has happened (or a refusal is
    final), the recovery ledger is still on disk, and the writer is about to remove it. The
    `rm` PATH shim the plan suggested cannot work here: a script in writable scratch cannot
    be executed inside the boundary, which is one of the legs the suite proves.
    """
    old = ('        if [ -n "$work" ] && [ -f "$work/.upgrade-gopls" ]; then\n'
           '            rm -rf "$work"\n'
           '        fi')
    new = ('        if [ -n "$work" ] && [ -f "$work/.upgrade-gopls" ]; then\n'
           '            ' + PAUSE_BODY +
           '            rm -rf "$work"\n'
           '        fi')
    return replace_once(source, old, new, 'pause-before-cleanup')


def patch_break_rollback(source: str) -> str:
    """Make one rollback copy fail, so recovery is genuinely incomplete."""
    old = 'if ! cp -p "$backup_dir/$j" "${dests[$j]}"; then'
    new = 'if [ "$j" -eq 0 ] || ! cp -p "$backup_dir/$j" "${dests[$j]}"; then'
    return replace_once(source, old, new, 'break-rollback')


# name -> (tree-relative file the patch rewrites, the patch itself)
PATCHES = {
    'pause-after-backup-2': (wt.PUBLISHER, patch_pause_after_backup),
    'pause-after-copy-2': (wt.PUBLISHER, patch_pause_after_copy),
    'fail-last-destination': (wt.PUBLISHER, patch_fail_last_destination),
    'truncate-then-fail': (wt.PUBLISHER, patch_truncate_then_fail),
    'break-rollback': (wt.PUBLISHER, patch_break_rollback),
    # R11's two faults in one patch: a truncated destination (so there is a restore to
    # make) and a refused rollback copy (so the recovery is genuinely incomplete).
    'truncate-and-break-rollback': (wt.PUBLISHER,
                                    lambda source: patch_break_rollback(
                                        patch_truncate_then_fail(source))),
    'pause-after-published': (wt.WRITER, patch_pause_after_published),
    'pause-after-decided': (wt.WRITER, patch_pause_after_decided),
    'pause-before-cleanup': (wt.WRITER, patch_pause_before_cleanup),
}


# --- normalization and the line classifier ----------------------------------

class Unknown:
    """A diagnostic line no classifier entry claims: always a failure."""

    def __init__(self, line: str) -> None:
        self.line = line


def normalize(text: str, *, root: pathlib.Path, tmpdir: pathlib.Path,
              proxy: str) -> str:
    """The only text normalization: paths the two sides spell differently.

    Applied to stdout/stderr and to the records whose path fields echo the scratch, never to
    published bytes. Longest first, so a name that contains another is replaced once; a
    scratch directory under TMPDIR is therefore `<TMP>/<scratch>`, both halves normalized.
    """
    replacements = [
        (str(tmpdir), '<TMP>'),
        (os.path.realpath(tmpdir), '<TMP>'),
        (str(root), '<ROOT>'),
        (os.path.realpath(root), '<ROOT>'),
        (proxy, '<PROXY>'),
    ]
    for value, token in sorted(replacements, key=lambda item: -len(item[0])):
        if value:
            text = text.replace(value, token)
    text = re.sub(r'upgrade-gopls\.publish\.[A-Za-z0-9]{6,}(?![A-Za-z0-9-])', '<PUBWORK>',
                  text)
    text = re.sub(r'upgrade-gopls\.[A-Za-z0-9]{6,}(?![A-Za-z0-9-])', '<WORK>', text)
    text = re.sub(r'gopls-closure-proposal\.[A-Za-z0-9]{6,}(?![A-Za-z0-9-])', '<PROPOSAL>',
                  text)
    return text


# The closed classifier: (kind, pattern). A line is claimed by the first entry whose pattern
# matches it whole; the kind and the captured groups are the token, so both sides must agree
# on both. An unclaimed line is red.
CLASSIFIER = [
    ('summary-gopls', re.compile(r'^gopls: (\S+) -> (\S+)$')),
    ('summary-go', re.compile(r'^go:\s+(\S+) -> (\S+)$')),
    ('summary-directive', re.compile(r'^go directive: (\S+) -> (\S+)$')),
    ('summary-module', re.compile(r'^module (\S+): (\S+) -> (\S+)$')),
    ('summary-modules', re.compile(r'^modules: (\d+) selected, (\d+) unchanged$')),
    ('summary-gosum', re.compile(r'^go\.sum: (\d+) -> (\d+) lines, (\d+) added, '
                                 r'(\d+) removed$')),
    ('summary-gosum-line', re.compile(r'^  ([+-]) (\S+) (\S+) (\S+)$')),
    ('summary-file', re.compile(r'^files\[([\w.]+)\]: (\S+) -> (\S+)$')),
    ('summary-notice', re.compile(r'^notice (\S+) (\S+): \((\S+)\) -> (\S+)$')),
    ('summary-notices', re.compile(r'^notice files: (\d+) transported$')),
    ('summary-signatures', re.compile(r'^signature inventory: (\d+) record\(s\)$')),
    ('summary-determination', re.compile(r'^determination: carried=(\w+) reviewer=(\S*) '
                                         r'reviewed_on=(\S*)$')),
    ('summary-determination-proposed', re.compile(r'^determination: (\w+) '
                                                  r'\(carried=(\w+)\)$')),
    ('summary-digests', re.compile(r'^scope digests: go\.mod=(\S+) go\.sum=(\S+)$')),
    ('summary-git-diff', re.compile(r'^git diff -- (\S+ ?\S*)$')),
    ('missing-prerequisite', re.compile(r'^missing prerequisite: (\S+)$')),
    ('report-published', re.compile(r'^gopls-closure: published \((\S+)\):$')),
    ('report-destination', re.compile(r'^  (examples/\S+)$')),
    ('report-unchanged', re.compile(r'^gopls-closure: unchanged \((\S+)\); nothing '
                                    r'published$')),
    ('check-verified', re.compile(r'^gopls-closure: committed closure verified$')),
    ('check-gopls', re.compile(r'^gopls=(\S+)$')),
    ('check-go', re.compile(r'^go=(\S+)$')),
    ('refusal', re.compile(r'^gopls-closure: refusing (.*)$')),
    # Both engines print the renewal refusal as the same bare sentence; it carries the
    # module identity the review was bound to, which is what the row compares.
    ('renewal-refusal', re.compile(r'^module-channel determination requires renewed '
                                   r'review: (.*)$')),
    ('proposal-retained', re.compile(r'^gopls-closure: proposal retained at (.+)$')),
    ('diagnostic', re.compile(r'^gopls-closure: (.*)$')),
    ('oracle-diagnostic', re.compile(r'^error: (.*)$')),
    ('go-transcript', re.compile(r'^gopls-closure-update: (.*)$')),
    ('proposal-hint', re.compile(r'^  review those exact bytes, then rerun the renewal '
                                 r'against them:$')),
    ('proposal-rerun', re.compile(r'^    (?:bash|avm-pin) .*$')),
    ('proposal-rerun-option', re.compile(r'^      --proposal .*$')),
    ('proposal-intro', re.compile(r'^Publishing does not approve anything; review the '
                                  r'diff before committing:$')),
    ('proposal-diff', re.compile(r'^  git diff -- (\S+) ?(\S*)$')),
    ('pause-observed', re.compile(r'^pause observed: \S+$')),
    ('fixture-seam', re.compile(r'^avm-pin-fixture: (.*)$')),
    ('gates-intro', re.compile(r'^Next gates for this change:$')),
    ('gates-command', re.compile(r'^  (\S.*)$')),
    ('gates-continuation', re.compile(r'^    (\S.*)$')),
]

# Declared text differences, each witnessed by the row that names it: (side, pattern,
# token). The first entry matching a line claims it. A token of None drops the line; the row
# then asserts the declared content directly (D12's usage text, D17's gate lists).
MAPPING = [
    # D12: the usage text. The shell writer names python3, go, sha256sum and cmp as its
    # prerequisites; the Go writer has no such prerequisite to name (ADR 0017).
    ('oracle', re.compile(r'^usage: upgrade-gopls\.sh VERSION .*$'), None),
    ('oracle', re.compile(r'^       upgrade-gopls\.sh --check$'), None),
    ('oracle', re.compile(r'^Stage golang\.org/x/tools/gopls VERSION for .*$'), None),
    ('oracle', re.compile(r'^Go version the example pins.*$'), None),
    ('oracle', re.compile(r'^licenses and the Dockerfile assertion as one transaction.*$'),
     None),
    ('oracle', re.compile(r'^ +\[--proposal DIR\]$'), None),
    ('oracle', re.compile(r'^required whenever the reviewed scope changes \(a new module '
                          r'graph, sums, notice$'), None),
    ('oracle', re.compile(r'^layout or policy\); a rerun of the committed version changes '
                          r'nothing\. --proposal$'), None),
    ('oracle', re.compile(r'^binds renewed review to a proposal this command retained '
                          r'earlier and refuses if$'), None),
    ('oracle', re.compile(r'^those bytes changed\. --check verifies the committed bytes '
                          r'offline and publishes$'), None),
    ('oracle', re.compile(r'^nothing\.$'), None),
    ('oracle', re.compile(r'^Prerequisites: python3 >= 3\.11, go >= 1\.24, network '
                          r'access\. Never in CI\.$'), None),
    ('go', re.compile(r'^usage: gopls-upgrade --root DIR VERSION .*$'), None),
    ('go', re.compile(r'^       gopls-upgrade --root DIR --check$'), None),
    # D17: the next-gates hint. The shell writer names the Python tools (and a `compare`
    # invocation one level off its own directory); the Go writer names the Go commands.
    # Each side's block is dropped here and asserted whole by `declared_gates`, so a change
    # to either engine's hint reddens rather than passing as an unrelated difference.
    ('oracle', re.compile(r'^  bash script/dev/upgrade-gopls\.sh --check$'), None),
    ('oracle', re.compile(r'^  python3 examples/layers/go-dev/gopls_closure\.py check '
                          r'\\$'), None),
    ('oracle', re.compile(r'^    examples/layers/go-dev/data/gopls-closure --expect-gopls '
                          r'VERSION --expect-go GOVERSION$'), None),
    ('oracle', re.compile(r'^  python3 script/dev/gopls-closure-update\.py compare '
                          r'PROPOSAL_DIR DATA_DIR$'), None),
    ('oracle', re.compile(r'^  python3 script/test/gopls-closure-pins\.py --go-root '
                          r'PATH$'), None),
    ('oracle', re.compile(r'^  python3 script/test/gopls-closure-maintenance\.py '
                          r'--go-root PATH$'), None),
    ('oracle', re.compile(r'^  bash script/test/example-layers\.sh --self-test$'), None),
    ('oracle', re.compile(r'^  bash script/test/contracts\.sh$'), None),
    ('go', re.compile(r'^  avm-pin gopls-upgrade --root "\$PWD" --check$'), None),
    ('go', re.compile(r'^  go test -count=1 \./internal/publication/\.\.\. '
                      r'\./internal/goplsstage/\.\.\. \./internal/goplswriter/\.\.\.$'),
     None),
    ('go', re.compile(r'^  bash script/test/contracts\.sh$'), None),
    # D15: the proposal-drift refusal, one sentence in two engine vocabularies — the shell
    # stager's transcript line and the Go writer's refusal. One token, carrying the file
    # that drifted, so the wording is declared and the subject still compared; R06 is the
    # row that prints both.
    ('oracle', re.compile(r'^gopls-closure-update: the reviewed proposal changed since it '
                          r'was retained: (\S+)$'), 'proposal-drift'),
    ('go', re.compile(r'^gopls-closure: refusing the reviewed proposal changed since it '
                      r'was retained: (\S+)$'), 'proposal-drift'),
    # D16: the stager transcript's run-local line. The shell stager prints that it bound
    # the supplied proposal; the Go writer carries the same fact in its publication
    # result and prints nothing. The row asserts the oracle's line directly.
    ('oracle', re.compile(r'^proposal bound: .*$'), None),
    # D16: the stager transcript's missing-input line. The shell stager names the file it
    # could not read; the Go writer reports the partial state without it. R17 asserts both.
    ('oracle', re.compile(r'^gopls-closure-update: missing input: (\S+)$'), None),
    # D15: the one Dockerfile-slot refusal, in two engine vocabularies (the shell stager
    # names the file, the Go writer does not). One token, no groups: the row's own check
    # names the sentence. R19 witnesses both.
    ('oracle', re.compile(r'^gopls-closure-update: Dockerfile: expected exactly one ARG '
                          r'GOPLS_VERSION line$'), 'dockerfile-slot'),
    # D15: one sentence, two prefixes (the staging transcript vs the writer's own
    # diagnostic) for the committed-bytes drift R14b provokes. The file it names is
    # compared; the prefix is declared.
    ('oracle', re.compile(r'^gopls-closure-update: (\S+: bytes differ from the committed '
                          r'digest)$'), 'bytes-drifted'),
    ('go', re.compile(r'^gopls-closure: (\S+: bytes differ from the committed digest)$'),
     'bytes-drifted'),
    ('go', re.compile(r'^gopls-closure-update: expected exactly one ARG GOPLS_VERSION '
                      r'line$'), 'dockerfile-slot'),
    # D16 again: the rerun hint each engine prints after retaining a proposal. The shell
    # writer names itself, wrapped across two lines (the argv is the launcher's, the line
    # break is the shell's); the Go writer names the verb on one line. Both are dropped
    # here and each side's shape is asserted by `rerun_hint`, so a rewritten hint reddens.
    ('oracle', re.compile(r'^    bash <ROOT>/script/dev/upgrade-gopls\.sh v0\.0\.3 '
                          r'--review-determination YYYY-MM-DD --reviewer NAME \\$'), None),
    ('oracle', re.compile(r'^      --proposal <TMP>/<PROPOSAL>$'), None),
    # D4/D15, the incomplete-recovery texts. The shell writer reports the failed rollback
    # copy and names the backup, then says the outcome is undecided. The Go writer reports
    # the same refused copy, then names *two* retained scratch directories (its publication
    # work dir and the invocation scratch, D4) where the shell writer names one.
    ('oracle', re.compile(r'^error: rollback failed: (\S+); recovery backup: '
                          r'<TMP>/<WORK>/publish-backup/\d+$'), 'rollback-failed'),
    ('go', re.compile(r'^restore incomplete \((\S+): .*\)$'), 'rollback-failed'),
    # D3/D4: what each engine says about the material it kept. The shell writer folds the
    # retention into the sentence that reports the interruption; the Go writer prints it as
    # its own line, naming both directories it kept (D4). Both lines are dropped -- what is
    # retained is asserted by the row's `retains` declaration and `retained_recovery` -- so
    # the sentences that *are* compared stay one-to-one.
    ('oracle', re.compile(r'^error: publication result undecided; recovery\.json and '
                          r'publish-backup are retained$'), None),
    ('go', re.compile(r'^recovery material retained at <TMP>/<PUBWORK>$'), None),
    ('go', re.compile(r'^owner scratch retained at <TMP>/<WORK>$'), None),
    # The STOP sentence is one token either way; the directory names in it are D4's
    # (one work dir against a work dir plus the invocation scratch), so the token carries
    # no groups and `stop_names` asserts each side's sentence where a row names it.
    ('oracle', re.compile(r'^STOP: recover <TMP>/<WORK> before further '
                          r'edits/builds/commits$'), 'stop-recover'),
    ('go', re.compile(r'^STOP: recover <TMP>/<PUBWORK> together with <TMP>/<WORK> before '
                      r'further edits/builds/commits$'), 'stop-recover'),
    # D15, the interrupted-run texts: a pause seam is one observed event in two vocabularies
    # (the oracle patch's `pause observed:` line, classified above, and the Go seam's own), and
    # the three outcomes a signal can land in are one sentence each per engine.
    ('go', re.compile(r'^avm-pin-fixture: paused at .*$'), 'pause-observed'),
    ('oracle', re.compile(r'^error: interrupted while taking backups; sources unchanged; '
                          r'recovery material retained at <TMP>/<WORK>$'),
     'interrupted-before-publication'),
    ('go', re.compile(r'^interrupted before publication; sources unchanged$'),
     'interrupted-before-publication'),
    ('oracle', re.compile(r'^error: publication interrupted; sources restored '
                          r'\(originally absent files removed\); recovery material '
                          r'retained at <TMP>/<WORK>$'), 'interrupted-restored'),
    ('go', re.compile(r'^publication interrupted; sources restored$'),
     'interrupted-restored'),
    ('oracle', re.compile(r'^error: publication result undecided when the signal arrived; '
                          r'recovery material retained at <TMP>/<WORK>$'), 'undecided'),
    ('go', re.compile(r'^publication result undecided when the signal arrived$'),
     'undecided'),

    ('go', re.compile(r'^    avm-pin gopls-upgrade --root "\$PWD" VERSION '
                      r'--review-determination YYYY-MM-DD --reviewer NAME --proposal '
                      r'<TMP>/<PROPOSAL>$'), None),
    # D15, first entry: the same publication failure, two engine texts. The oracle names the
    # destination and the inclusive restore; the Go writer narrates the refusal and its
    # reason. Both map to one token carrying the destination, which is what the row compares;
    # the wording is declared here and witnessed by R02's first leg, the row that prints it.
    ('oracle', re.compile(r'^error: failed to publish (\S+); restoring attempted files '
                          r'inclusively$'), 'publish-failed'),
    ('go', re.compile(r'^publication failed \((\S+): the fixture refused the write\); '
                      r'restoring$'), 'publish-failed'),
]

MAPPING_USES: dict[int, int] = {}

# Lines neither engine decided: the shell's own diagnostics, dropped on both platforms. bash
# 3.2 (macOS) reports the builtin `read` its signal interrupted; bash 5 (Linux) restarts that
# read and reports nothing. The class is therefore not in MAPPING, which requires every entry
# to be witnessed by a row: a line one platform never prints cannot be a declaration about
# both. The pause it interrupted is observed by the patch's own line (PAUSE_BODY).
NOISE = [
    ('oracle', re.compile(r'^<ROOT>/script/(?:dev/upgrade-gopls\.sh|build/'
                          r'transactional-publish\.sh): line \d+: <TMP>/pause\.fifo: '
                          r'Interrupted system call$')),
]


def classify_line(line: str, side: str):
    for entry_side, pattern in NOISE:
        if entry_side == side and pattern.match(line) is not None:
            return None
    for index, (entry_side, pattern, token) in enumerate(MAPPING):
        if entry_side != side:
            continue
        match = pattern.match(line)
        if match is None:
            continue
        MAPPING_USES[index] = MAPPING_USES.get(index, 0) + 1
        if token is None:
            return None
        return (token, match.groups())
    for kind, pattern in CLASSIFIER:
        match = pattern.match(line)
        if match is not None:
            return (kind, match.groups())
    return Unknown(line)


def classify(text: str, side: str) -> list:
    """The tokens of one stream. Blank lines are not compared on either side.

    A blank line separates blocks; it carries nothing either engine decided, so dropping it
    symmetrically keeps the two sequences comparable without making the oracle's own blank
    lines (its usage text has several) a declared difference, which they are not.
    """
    tokens = []
    for line in text.splitlines():
        if line.strip() == '':
            continue
        token = classify_line(line, side)
        if token is not None:
            tokens.append(token)
    return tokens


def describe(tokens: list, limit: int = 10) -> str:
    rendered = []
    for token in tokens[:limit]:
        if isinstance(token, Unknown):
            rendered.append(f'unknown {token.line!r}')
        else:
            rendered.append(f'{token[0]}{list(token[1])}')
    if len(tokens) > limit:
        rendered.append(f'... {len(tokens) - limit} more')
    return ' | '.join(rendered)


def token_difference(left: list, right: list) -> str:
    """The first token the two sequences disagree on, with its neighbours."""
    for index, (one, other) in enumerate(zip(left, right)):
        if one != other:
            return (f'first difference at token {index}: '
                    f'oracle {describe([one])} Go {describe([other])}')
    if len(left) != len(right):
        longer, side = (left, 'oracle') if len(left) > len(right) else (right, 'Go')
        return (f'the {side} stream has {len(longer)} tokens past the other\'s: '
                f'{describe(longer[min(len(left), len(right)):])}')
    return ''


def tokens_of_kind(tokens: list, kind: str) -> list:
    return [token for token in tokens if not isinstance(token, Unknown) and token[0] == kind]


def texts_of(tokens: list, kind: str) -> list[str]:
    return [token[1][0] for token in tokens_of_kind(tokens, kind)]


# --- observations -----------------------------------------------------------

class Run:
    """Everything one side's run produced, observed the same way on both sides."""

    def __init__(self, side: str, *, root: pathlib.Path, tmpdir: pathlib.Path,
                 status: int, stdout: str, stderr: str, tree_before: dict,
                 tree_after: dict, tmp_before: dict, tmp_after: dict, requests: list,
                 extra: dict | None = None) -> None:
        self.side = side
        self.root = root
        self.tmpdir = tmpdir
        self.status = status
        self.stdout = stdout
        self.stderr = stderr
        self.tree_before = tree_before
        self.tree_after = tree_after
        self.tmp_before = tmp_before
        self.tmp_after = tmp_after
        self.requests = requests
        self.extra = extra or {}
        self.patched = None
        self.tokens = None
        # The proxy origin this run spoke to; a run without one needs no <PROXY> token.
        self.proxy_url = ''

    def tokes(self) -> list:
        # Normalization is text-only and declared (see `normalize`): the streams carry the
        # paths each side happens to use, published bytes never do.
        if self.tokens is None:
            self.tokens = classify(self.normalized_stdout(), self.side) + \
                classify(self.normalized_stderr(), self.side)
        return self.tokens

    def normalized_stdout(self) -> str:
        return normalize(self.stdout, root=self.root, tmpdir=self.tmpdir,
                         proxy=self.proxy_url)

    def normalized_stderr(self) -> str:
        return normalize(self.stderr, root=self.root, tmpdir=self.tmpdir,
                         proxy=self.proxy_url)

    def changed(self) -> dict[str, tuple]:
        before = visible(self.tree_before, self.patched)
        after = visible(self.tree_after, self.patched)
        return {name: value for name, value in after.items()
                if before.get(name) != value}

    def removed(self) -> list[str]:
        before = visible(self.tree_before, self.patched)
        after = visible(self.tree_after, self.patched)
        return sorted(name for name in before if name not in after)

    def file(self, relative: str):
        path = self.root / relative
        return path.read_bytes() if path.is_file() else None

    def mode(self, relative: str):
        try:
            return (self.root / relative).stat().st_mode & 0o777
        except OSError:
            return None

    def kept(self, name: str) -> bool:
        return any(entry == name or entry.startswith(name + '/')
                   for entry in self.tree_after)


class StubSide:
    """A do-nothing writer: the oracle's status, no output, no writes (SC-1)."""

    def __init__(self, oracle: Run) -> None:
        self.side = 'stub'
        self.root = oracle.root
        self.tmpdir = oracle.tmpdir
        self.status = oracle.status
        self.stdout = ''
        self.stderr = ''
        self.tree_before = dict(oracle.tree_before)
        self.tree_after = dict(oracle.tree_before)
        self.tmp_before = {}
        self.tmp_after = {}
        self.requests = []
        self.extra = {}

    def tokes(self) -> list:
        return []

    def normalized_stdout(self) -> str:
        return ''

    def normalized_stderr(self) -> str:
        return ''

    proxy_url = ''
    # The stub never ran, so it has no scratch root and no children to ask about.
    supervisor_root = None

    def file(self, relative: str):
        return None

    def mode(self, relative: str):
        return None

    def kept(self, name: str) -> bool:
        return False

    def changed(self) -> dict:
        # A writer that wrote nothing changed nothing. It is present as a method rather
        # than absent so that SC-1 reddens on the frozen changed-path map and the frozen
        # tokens, not on an AttributeError that only looks like a red row.
        return {}


def visible(entries: dict, patched: str | None = None) -> dict:
    """The entries the two sides must agree on: everything but their writer files.

    A row that patches a shared file (the publication engine a pause or a fault is
    installed in) declares it here: the patched copy is that row's fault, not a second
    implementation the comparison is about. A directory that exists only to hold a
    declared writer file (``script/dev/`` in the Go tree, which carries no shell writer)
    is declared with it.
    """
    declared = set(WRITER_FILES)
    if patched is not None:
        declared.add(PATCHES[patched][0])
    for name in list(declared):
        parent = pathlib.PurePosixPath(name).parent.as_posix()
        if parent not in ('', '.'):
            declared.add(parent)
    return {name: value for name, value in entries.items()
            if name.rstrip('/') not in declared}


def module_requests(paths: list[str]) -> set[str]:
    """The module objects a run asked the proxy for (4a's rule: a set, not a list)."""
    objects = set()
    for path in paths:
        if '/@v/' not in path or path.endswith('/@v/list') or path.endswith('/@latest'):
            continue
        objects.add(path)
    return objects


def frozen_tokens(tokens: list) -> list:
    """A token sequence in `frozen-writer.json`'s shape: [kind, [groups]] per token."""
    return [[token[0], list(token[1])] for token in tokens
            if not isinstance(token, Unknown)]


def frozen_changed(run: 'Run') -> dict[str, list]:
    """Every path the run changed, in `frozen-writer.json`'s shape."""
    return {name: [kind, f'{mode:04o}', digest]
            for name, (kind, mode, digest) in sorted(run.changed().items())}


def frozen_difference(observed: dict, frozen: dict) -> str:
    problems = []
    for name in sorted(set(observed) | set(frozen)):
        if name not in frozen:
            problems.append(f'{name} only in the run')
        elif name not in observed:
            problems.append(f'{name} only in frozen-writer.json')
        elif observed[name] != frozen[name]:
            problems.append(f'{name}: run {observed[name]} frozen {frozen[name]}')
        if len(problems) >= 6:
            problems.append('...')
            break
    return '; '.join(problems)


def load_frozen(path: pathlib.Path) -> dict:
    """`frozen-writer.json`, shape-checked: a malformed entry is red, never a skip."""
    document = json.loads(path.read_text()) if path.is_file() else {}
    check('frozen-writer.json is an object of row observations',
          isinstance(document, dict) and bool(document), str(path))
    for name, entry in document.items():
        shape = (isinstance(entry, dict) and isinstance(entry.get('status'), int)
                 and isinstance(entry.get('tokens'), list)
                 and isinstance(entry.get('changed'), dict)
                 and isinstance(entry.get('module_objects'), (list, type(None))))
        check(f'frozen-writer.json entry {name!r} has the frozen shape', bool(shape),
              str(entry)[:200])
    return document


def tree_difference(left: dict, right: dict, limit: int = 6) -> str:
    problems = []
    for name in sorted(set(left) | set(right)):
        if name not in right:
            problems.append(f'{name} only in the oracle')
        elif name not in left:
            problems.append(f'{name} only in the Go tree')
        elif left[name] != right[name]:
            problems.append(f'{name} differs: oracle {left[name]} Go {right[name]}')
        if len(problems) >= limit:
            problems.append('...')
            break
    return '; '.join(problems)


# --- one comparison ---------------------------------------------------------

class RowRun:
    """One comparison: the same row's two sides, and the row's declarations."""

    def __init__(self, row, label: str, oracle: Run, go: Run, reminder=None) -> None:
        self.row = row
        self.label = label
        self.oracle = oracle
        self.go = go
        self.reminder = reminder or {}
        self.compared_files = 0
        self.declared_checks = (list(row.checks) + list(row.case_checks.get(label, [])) +
                                list(row.case_checks.get('*', [])))

    def side(self, name: str) -> Run:
        return self.oracle if name == 'oracle' else self.go

    def describe(self) -> str:
        return f'R{self.row.name}' + (f'/{self.label}' if self.label else '')

    def patch_name(self) -> str | None:
        return self.oracle.extra.get('patch')


def compare(run: RowRun) -> list[str]:
    """The one comparison every row runs, including under the do-nothing control.

    It returns its failures instead of recording them, so SC-1 can ask the same question of
    a stub and require a non-empty answer.
    """
    failures: list[str] = []
    row, oracle = run.row, run.oracle
    go = run.go
    label = run.describe()

    def expect(name: str, condition: bool, detail: str = '') -> None:
        if not condition:
            failures.append(f'{label} {name}' + (f' ({detail})' if detail else ''))

    expect('the oracle exited with the declared status', oracle.status in row.oracle_statuses,
           f'{oracle.status}, declared {sorted(row.oracle_statuses)}')
    expect('the Go writer exited with the declared status', go.status in row.go_statuses,
           f'{go.status}, declared {sorted(row.go_statuses)}')
    frozen = FROZEN_DOCUMENT.get(label)
    if frozen is None:
        failures.append(f'frozen-writer.json has no entry for {label}')
    else:
        # The values frozen at S1, while the shell writer was still live: the Go side's
        # status, its classified stream, and every path its checkout changed. Without
        # them a row whose own declared checks a do-nothing writer satisfies (a data
        # directory kept, destinations untouched) would pass a writer that wrote nothing.
        expect('the Go writer exited with the frozen status', go.status == frozen['status'],
               f'{go.status}, frozen {frozen["status"]}')
        expect('the Go writer printed the frozen tokens',
               frozen_tokens(go.tokes()) == frozen['tokens'],
               token_difference([(kind, tuple(groups))
                                 for kind, groups in frozen['tokens']],
                                go.tokes()))
        expect('the Go checkout changed exactly the frozen paths',
               frozen_changed(go) == frozen['changed'],
               frozen_difference(frozen_changed(go), frozen['changed']))
        if frozen['module_objects'] is not None:
            observed = sorted(module_requests(go.requests))
            expect('the Go stager asked for the frozen module objects',
                   observed == frozen['module_objects'],
                   f'{observed}, frozen {frozen["module_objects"]}')
    for side, observed in (('oracle', oracle), ('Go', go)):
        unknown = [token.line for token in observed.tokes() if isinstance(token, Unknown)]
        expect(f'the {side} stream is classified', not unknown, f'unknown: {unknown[:3]}')
    if row.equal_tokens:
        expect('the two sides printed the same token sequence',
               oracle.tokes() == go.tokes(),
               f'oracle [{describe(oracle.tokes())}] Go [{describe(go.tokes())}] '
               + token_difference(oracle.tokes(), go.tokes()))
    if row.compared:
        left = visible(oracle.tree_after, run.patch_name())
        right = visible(go.tree_after, run.patch_name())
        differences = tree_difference(left, right)
        run.compared_files += sum(1 for name in set(left) & set(right)
                                  if left[name][0] == 'file')
        expect('the checkouts hold the same paths, bytes and modes', not differences,
               differences)
    for side, observed in (('oracle', oracle), ('Go', go)):
        if side.lower() in [name.lower() for name in row.retains]:
            expect(f'the {side} writer retained its recovery material',
                   bool(observed.tmp_after), 'nothing under its TMPDIR')
        else:
            expect(f'the {side} writer removed its scratch material',
                   not observed.tmp_after, str(sorted(observed.tmp_after)[:4]))
    if row.compares_requests:
        for side, observed in (('oracle', oracle), ('Go', go)):
            objects = module_requests(observed.requests)
            expect(f'the {side} stager asked the proxy for module objects',
                   len(objects) >= MINIMUM_REQUESTS, f'{len(objects)} objects')
        if row.same_requests:
            expect('both sides requested the same module objects',
                   module_requests(oracle.requests) == module_requests(go.requests),
                   'oracle only ' + str(sorted(module_requests(oracle.requests) -
                                               module_requests(go.requests))[:3]) +
                   ' Go only ' + str(sorted(module_requests(go.requests) -
                                            module_requests(oracle.requests))[:3]))
    for specific in run.declared_checks:
        specific(run, expect)
    return failures


# --- rows -------------------------------------------------------------------

def _statuses(value) -> tuple:
    return value if isinstance(value, tuple) else (value,)


class Row:
    """A row of the plan's §5.3 table.

    `oracle_statuses` and `go_statuses` are declared per side: that is where D1, D2, D3, D8,
    D9 and D13 live, and declaring them is also what makes the do-nothing control red on a
    row whose only other evidence is a printed line. `retains` names the sides that keep
    their recovery material (D3, D8).
    """

    def __init__(self, name: str, family: str, *, oracle_status, go_status,
                 arguments=(), oracle_arguments=None, go_arguments=None,
                 arguments_fn=None, oracle_env=None, go_env=None, patch: str | None = None,
                 go_seams: str = '', hold=None, signal_at=None, mutate=None,
                 compared: bool = True, equal_tokens: bool = True,
                 retains=(), compares_requests: bool = True, same_requests: bool = True,
                 checks=(), cases=None, case_checks=None, copy_from: str | None = None,
                 umask: int | None = None, tmpdir_quote: bool = False,
                 signalled: tuple[str, ...] = ('oracle', 'go'),
                 publishes: bool = False) -> None:
        self.name = name
        self.family = family
        self.oracle_statuses = _statuses(oracle_status)
        self.go_statuses = _statuses(go_status)
        self.arguments = list(arguments)
        self.oracle_arguments = oracle_arguments
        self.go_arguments = go_arguments
        self.arguments_fn = arguments_fn
        self.oracle_env = oracle_env or {}
        self.go_env = go_env or {}
        self.patch = patch
        self.go_seams = go_seams
        self.hold = hold
        self.signal_at = signal_at
        self.mutate = mutate
        self.compared = compared
        self.equal_tokens = equal_tokens
        self.retains = tuple(retains)
        self.compares_requests = compares_requests
        # `same_requests` is the set equality that follows the two floors. It is declared
        # apart because one row cannot have it: a row whose signal is delivered the moment a
        # held request arrives compares the objects each stager had asked for *by then*, and
        # that set is whichever order that engine asks in -- a scheduling fact, not a rule.
        # Such a row keeps the per-side floors and asserts the request it held instead.
        self.same_requests = same_requests
        self.checks = list(checks)
        # `cases` makes a row of several invocations of the same rule (R02's two legs, R15's
        # six argv shapes). A case may override the statuses, the argv, the environment, the
        # TMPDIR or the fault it installs, and `case_checks` adds expectations by label
        # ('*' applies to every case).
        self.cases = cases
        self.case_checks = case_checks or {}
        self.copy_from = copy_from
        self.umask = umask
        self.tmpdir_quote = tmpdir_quote
        # The sides that get the delivered signal. A window one engine does not have (D9's
        # refusal cleanup is a transaction window in the shell writer only) is declared here
        # rather than turning into a wait for an observation that cannot be made.
        self.signalled = tuple(signalled)
        # SC-4's "at least six compared files" is a *publish* row's floor (plan §5.5): a
        # refusal row publishes nothing and is judged on its refusal, its status and the
        # tree it did not touch.
        self.publishes = publishes
        self.compared_files = 0

    def arguments_for(self, side: str) -> list[str]:
        if side == 'oracle' and self.oracle_arguments is not None:
            return list(self.oracle_arguments)
        if side == 'go' and self.go_arguments is not None:
            return list(self.go_arguments)
        return list(self.arguments)


# --- the context: trees, runs, synchronisation ------------------------------

class Context:
    def __init__(self, *, go_root: pathlib.Path, workspace: pathlib.Path, proxy,
                 binary: pathlib.Path, supervisor_root: pathlib.Path,
                 launcher: pathlib.Path) -> None:
        self.go_root = go_root
        self.workspace = workspace
        self.proxy = proxy
        self.binary = binary
        self.supervisor_root = supervisor_root
        self.launcher = launcher
        self.runs: dict[str, list[RowRun]] = {}
        # What a case's `prepare` observed before the run (mtimes), keyed by row and label.
        self.scratch: dict[str, dict] = {}
        self.comparisons = 0
        self.rows_run = 0
        self.compared_files = 0
        self.children_logged = 0
        self.copy_entries = 0

    # --- trees ------------------------------------------------------------
    def seed(self, row: Row, side: str) -> Run:
        root = self.workspace / 'rows' / row.name / side
        tmpdir = self.workspace / 'rows' / row.name / f'tmp-{side}'
        if row.copy_from is not None:
            source = self.runs.get(row.copy_from)
            if not source:
                raise SystemExit(f'gopls-writer-parity: {row.copy_from} did not run, so '
                                 f'R{row.name} cannot start from its result')
            previous = source[-1].side(side)
            shutil.copytree(previous.root, root)
        else:
            # The oracle side carries the frozen shell writer and its two modules; the Go
            # side carries this checkout's launcher, which is the only writer file it has.
            sources = wt.oracle_sources() if side == 'oracle' else None
            wt.repository(root, sources=sources, go_version=fixture_module.PINNED_GO)
        # A row that starts from another row's result starts from its *settled* tree: the
        # patch a fault row installed is that row's, not the next one's (R11 copies R10's
        # tree, and R10 patched the publisher).
        self.reset_patched_files(root, side)
        tmpdir.mkdir(parents=True, exist_ok=True)
        return Run(side, root=root, tmpdir=tmpdir, status=0, stdout='', stderr='',
                   tree_before={}, tree_after={}, tmp_before={}, tmp_after={},
                   requests=[])

    def fresh_tmpdir(self, row: Row, side: str, name: str | None = None) -> pathlib.Path:
        path = self.workspace / 'rows' / row.name / f'tmp-{side}{"-" + (name or "")}'
        scratch_module.remove_tree(path)
        path.mkdir(parents=True, exist_ok=True)
        return path

    # --- one row ----------------------------------------------------------
    def execute(self, row: Row, index: int, total: int) -> None:
        # Printed before the row starts: a stall names the row it is in.
        progress(f'row {index}/{total} R{row.name} {row.family}')
        self.rows_run += 1
        # A row that neither finishes nor produces its observation fails with a traceback
        # naming the frame it was in, instead of holding the suite open.
        faulthandler.dump_traceback_later(ROW_DEADLINE, exit=True)
        try:
            self.run_row(row)
        except BaseException:
            progress(f'row {index}/{total} R{row.name} raised; the suite stops here instead '
                     'of running rows whose trees it cannot trust')
            raise
        finally:
            faulthandler.cancel_dump_traceback_later()

    def run_row(self, row: Row) -> None:
        oracle_seed = self.seed(row, 'oracle')
        go_seed = self.seed(row, 'go')
        self.identity_precondition(row, oracle_seed, go_seed)
        failures_before = len(Failures)
        for case in row.cases or [{'label': ''}]:
            saved = (row.oracle_statuses, row.go_statuses)
            if 'oracle_status' in case:
                row.oracle_statuses = _statuses(case['oracle_status'])
            if 'go_status' in case:
                row.go_statuses = _statuses(case['go_status'])
            label = case.get('label', '')
            progress(f'  case R{row.name}' + (f'/{label}' if label else ''))
            try:
                if case.get('prepare') is not None:
                    case['prepare'](self, row, oracle_seed, go_seed)
                if row.arguments_fn is not None:
                    oracle_arguments = row.arguments_fn(self, 'oracle', case)
                    go_arguments = row.arguments_fn(self, 'go', case)
                else:
                    oracle_arguments = case.get('oracle', row.arguments_for('oracle'))
                    go_arguments = case.get('go', row.arguments_for('go'))
                oracle = self.run_oracle(row, oracle_seed, oracle_arguments, label, case)
                go = self.run_go(row, go_seed, go_arguments, label, case)
                self.comparisons += 1
                self.record(RowRun(row, label, oracle, go,
                                   self.scratch.pop(f'R{row.name}/{label}', {})))
            finally:
                row.oracle_statuses, row.go_statuses = saved
        verdict = 'ok  ' if len(Failures) == failures_before else 'FAIL'
        progress(f'  {verdict} R{row.name}  ({self.comparisons} comparisons so far, '
                 f'{self.compared_files} paths compared)')

    def record(self, run: RowRun) -> None:
        failures = compare(run)
        for failure in failures:
            print(f'    FAIL {failure}')
            head, _, detail = failure.partition(' (')
            check(head, False, detail[:-1] if detail else '')
        if not failures:
            check(run.describe(), True)
        run.row.compared_files += run.compared_files
        self.compared_files += run.compared_files
        # Keyed by the row's declared name (`R01`, not `01`): `copy_from` and the row table
        # both name rows that way, and a key the lookup does not use is a row that silently
        # cannot start.
        self.runs.setdefault(f'R{run.row.name}', []).append(run)

    def identity_precondition(self, row: Row, oracle_seed: Run, go_seed: Run) -> None:
        """SC-6: both trees were built from the same bytes; only writer files differ."""
        left = visible(wt.entries(oracle_seed.root))
        right = visible(wt.entries(go_seed.root))
        check(f'R{row.name} both checkouts were built from the same committed bytes (SC-6)',
              left == right, tree_difference(left, right))

    # --- the oracle -------------------------------------------------------
    def run_oracle(self, row: Row, seed: Run, arguments: list[str], label: str,
                   case: dict) -> Run:
        root = seed.root
        tmpdir = self.tmpdir(row, 'oracle', label, case)
        tree_before = wt.entries(root)
        tmp_before = wt.declared_tmpdir(tmpdir, SCRATCH_PREFIXES) if tmpdir.is_dir() else {}
        self.reset_patched_files(root, 'oracle')
        patch = case.get('patch', row.patch)
        if patch is not None:
            self.install_patch(row, root, patch)
        hold = self.proxy.hold(*row.hold) if row.hold is not None else None
        stem = label or 'run'
        # The two ends of the pause channel live in the side's own TMPDIR: inside the tree
        # they would be published paths, and outside every declared prefix the shell's own
        # `line 39: …/pause-run.fifo: Interrupted system call` would be an undeclared path.
        pauses = row.signal_at in ('pause', 'cleanup')
        marker = tmpdir / 'pause.marker' if pauses else tmpdir / 'unused.marker'
        fifo = (tmpdir / 'pause.fifo') if pauses else None
        path = wt.writer_path(self.go_root, self.launcher)
        env = wt.environment(tree_root=root, go_root=self.go_root,
                             proxy_url=self.proxy.url(),
                             go_version=fixture_module.PINNED_GO, program_dir=self.launcher,
                             extra={'PATH': path, 'TMPDIR': str(tmpdir),
                                    'FIXTURE_PAUSE_MARKER': str(marker),
                                    'FIXTURE_PAUSE_FIFO': str(fifo),
                                    **row.oracle_env, **case.get('oracle_env', {})})
        mutate = row.mutate(root) if row.mutate is not None else None
        self.proxy.clear_requests()
        status, stdout, stderr = self.spawn(
            ['/bin/bash', str(root / wt.WRITER), *arguments], cwd=root, env=env,
            marker=marker, hold=hold, release_fifo=fifo, row=row, label=label,
            side='oracle', umask=row.umask, mutate=mutate)
        self.save_stream(row, 'oracle', stem, stdout, stderr)
        oracle = Run('oracle', root=root, tmpdir=tmpdir, status=status, stdout=stdout,
                     stderr=stderr, tree_before=tree_before, tree_after=wt.entries(root),
                     tmp_before=tmp_before, tmp_after=self.tmpdir_entries(tmpdir),
                     requests=self.proxy.requested_paths(),
                     extra={'patch': patch, 'label': label,
                            'proposal': proposal_of(stdout + stderr, tmpdir)})
        oracle.patched = PATCHES[patch][0] if patch is not None else None
        oracle.proxy_url = self.proxy.url()
        oracle.supervisor_root = self.supervisor_root
        return oracle

    # --- the Go side ------------------------------------------------------
    def run_go(self, row: Row, seed: Run, arguments: list[str], label: str,
               case: dict) -> Run:
        root = seed.root
        self.reset_patched_files(root, 'go')
        tmpdir = self.tmpdir(row, 'go', label, case)
        tree_before = wt.entries(root)
        tmp_before = wt.declared_tmpdir(tmpdir, SCRATCH_PREFIXES) if tmpdir.is_dir() else {}
        stem = label or 'run'
        children = root.parent / f'children-{stem}.log'
        capture = (root.parent / f'capture-{stem}').resolve()
        marker = root.parent / f'pause-{stem}.marker'
        pin_dir = self.workspace / 'pin'
        seams = [token for token in (case.get('seams', row.go_seams),) if token]
        seams.append(f'capture={capture}')
        env = wt.environment(tree_root=root, go_root=self.go_root,
                             proxy_url=self.proxy.url(),
                             go_version=fixture_module.PINNED_GO, program_dir=self.launcher,
                             extra={'PATH': f'{pin_dir}:'
                                            f'{wt.writer_path(self.go_root, self.launcher)}',
                                    'TMPDIR': str(tmpdir),
                                    'AVM_PIN_FIXTURE_SEAMS': ','.join(seams),
                                    'AVM_PIN_FIXTURE_CHILDREN': str(children),
                                    'AVM_PIN_FIXTURE_PAUSE_MARKER': str(marker),
                                    **row.go_env, **case.get('go_env', {})})
        resolved = subprocess.run(['/bin/bash', str(root / wt.AVM_PIN_SH)], cwd=str(root),
                                  env=env, capture_output=True, text=True, timeout=600)
        resolved_path = resolved.stdout.strip()
        check(f'R{row.name} {stem} the tree resolves the fixture writer through its PATH',
              resolved.returncode == 0 and
              os.path.realpath(resolved_path) == os.path.realpath(self.binary),
              f'{resolved_path} vs {self.binary}')
        self.proxy.clear_requests()
        # The same seams on both sides: a row that holds a request or changes an input while
        # the writer is staging stages both writers through the proxy, so the Go side gets
        # its own hold and its own mutation (one hold per request; `hold()` installs one).
        hold = self.proxy.hold(*row.hold) if row.hold is not None else None
        mutate = row.mutate(root) if row.mutate is not None else None
        # The Go side goes through the launcher a maintainer runs, not the fixture binary:
        # the launcher is what step 8 cut over, so the differential has to hold it too.
        status, stdout, stderr = self.spawn(
            ['/bin/bash', str(root / wt.WRITER), *arguments],
            cwd=root, env=env, marker=marker, hold=hold, release_fifo=None, row=row,
            label=label, side='go', umask=row.umask, mutate=mutate)
        logged = read_lines(children)
        copies = read_lines(capture / 'copies.log')
        go_stream = self.save_stream(row, 'go', stem, stdout, stderr)
        self.children_logged += len(logged)
        self.copy_entries += len(copies)
        go = Run('go', root=root, tmpdir=tmpdir, status=status, stdout=stdout,
                 stderr=stderr, tree_before=tree_before, tree_after=wt.entries(root),
                 tmp_before=tmp_before, tmp_after=self.tmpdir_entries(tmpdir),
                 requests=self.proxy.requested_paths(),
                 extra={'children': logged, 'label': label, 'copies': copies,
                        'capture': capture, 'stream': go_stream,
                        'proposal': proposal_of(stdout + stderr, tmpdir)})
        go.proxy_url = self.proxy.url()
        go.supervisor_root = self.supervisor_root
        return go

    # --- the scratch root -------------------------------------------------
    def save_stream(self, row: Row, side: str, stem: str, stdout: str,
                    stderr: str) -> pathlib.Path:
        """Keep each run's own output beside its tree: a red row has to be readable."""
        directory = self.workspace / 'streams' / row.name
        directory.mkdir(parents=True, exist_ok=True)
        (directory / f'{side}-{stem}.stdout').write_text(stdout)
        (directory / f'{side}-{stem}.stderr').write_text(stderr)
        return directory / f'{side}-{stem}.stdout'

    def tmpdir(self, row: Row, side: str, label: str, case: dict) -> pathlib.Path:
        """The side's TMPDIR for this case: fresh, inside the tree, or relative."""
        name = f'{side}-{label or "run"}'
        inside = case.get(f'{side}_tmpdir_in_tree')
        if inside:
            path = (self.workspace / 'rows' / row.name / side) / inside
            path.mkdir(parents=True, exist_ok=True)
            return path
        literal = case.get(f'{side}_tmpdir_literal')
        if literal:
            return pathlib.Path(literal)
        if row.tmpdir_quote:
            path = self.workspace / 'rows' / row.name / f'tmp-{name}-"quoted"'
        else:
            path = self.workspace / 'rows' / row.name / f'tmp-{name}'
        scratch_module.remove_tree(path)
        path.mkdir(parents=True, exist_ok=True)
        return path

    def tmpdir_entries(self, path: pathlib.Path) -> dict:
        return wt.declared_tmpdir(path, SCRATCH_PREFIXES) if path.is_dir() else {}

    # --- the boundary synchronisation -------------------------------------
    def spawn(self, argv, *, cwd, env, marker, hold, release_fifo, row: Row, label: str,
              side: str, umask=None, mutate=None):
        """Run one writer, delivering whatever this row synchronises on.

        Every step waits on an observation the run makes (a held request, a pause marker,
        the cleanup shim's marker), never on a sleep, and the release is unconditional so a
        writer that died is not waited on.
        """
        if marker is not None and pathlib.Path(marker).exists():
            pathlib.Path(marker).unlink()
        if release_fifo is not None:
            release_fifo.parent.mkdir(parents=True, exist_ok=True)
            if release_fifo.exists():
                release_fifo.unlink()
            os.mkfifo(release_fifo, 0o600)
        preexec = None
        if umask is not None:
            def preexec():
                os.umask(umask)
        process = subprocess.Popen(argv, cwd=str(cwd), env=env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True, preexec_fn=preexec)
        where = f'R{row.name}' + (f'/{label}' if label else '')
        signalled = side in row.signalled
        out_chunks: list[str] = []
        err_chunks: list[str] = []

        def drain(stream, sink):
            # Line by line, not `read()`: the run's own output is the observation a pause
            # seam is reached on, so it has to be visible while the writer is still alive.
            try:
                while True:
                    line = stream.readline()
                    if not line:
                        break
                    sink.append(line)
            except (OSError, ValueError):
                pass

        drains = [threading.Thread(target=drain, args=(process.stdout, out_chunks),
                                   daemon=True),
                  threading.Thread(target=drain, args=(process.stderr, err_chunks),
                                   daemon=True)]
        for thread in drains:
            thread.start()
        timed_out = False
        try:
            if hold is not None and not hold.wait(bound=SYNC_BOUND):
                check(f'{where} the held proxy request arrived', False, hold.path)
            # Wait for an observation only when this row's own seam is the thing that makes
            # it. Waiting for a pause marker or an rm marker on a row that never pauses was
            # the stall: 180s per side per case on a marker no writer was ever going to
            # write, which is why two rows took half an hour and a third never started.
            if signalled and row.signal_at == 'hold':
                check(f'{where} the supervisor delivered the signal',
                      wt.send_signal(self.supervisor_root, process.pid) == 'sent')
            if signalled and row.signal_at == 'pause':
                # The oracle's patch touches a marker file and then blocks on a FIFO; the Go
                # seam prints `avm-pin-fixture: paused at …` and blocks until the signal is
                # recorded, so its own stderr line is the observation.
                if not signalled:
                    reached = True
                elif release_fifo is not None:
                    reached = wait_for(marker, process=process)
                else:
                    reached = wait_for_output(err_chunks, 'avm-pin-fixture: paused at',
                                              process)
                check(f'{where} the run reached its pause window', reached,
                      'no pause observation appeared')
                check(f'{where} the supervisor delivered the signal',
                      wt.send_signal(self.supervisor_root, process.pid) == 'sent')
            if signalled and row.signal_at == 'cleanup':
                if not signalled:
                    cleaned = True
                elif release_fifo is not None:
                    cleaned = wait_for(marker, process=process)
                else:
                    cleaned = wait_for_output(err_chunks, 'avm-pin-fixture: paused at',
                                              process)
                check(f'{where} the run reached its cleanup window', cleaned,
                      'no cleanup observation appeared')
                check(f'{where} the supervisor delivered the signal',
                      wt.send_signal(self.supervisor_root, process.pid) == 'sent')
            if mutate is not None:
                mutate()
            if hold is not None:
                hold.release()
            if release_fifo is not None and release_fifo.exists():
                write_fifo(release_fifo)
            # The wait is on the writer itself, never on the pipe reaching EOF: a
            # descendant that outlives its writer would hold the pipe open forever, and
            # that is a hang, not a row.
            try:
                process.wait(timeout=CASE_DEADLINE)
            except subprocess.TimeoutExpired:
                timed_out = True
                # The kill goes through the supervisor for the same reason the row's signal
                # does: the suite's own `os.kill` is refused by the OS boundary.
                verdict = wt.kill_child(self.supervisor_root, process.pid)
                if verdict != 'sent':
                    progress(f'--- {where} the supervisor did not kill the writer: '
                             f'{verdict}')
                try:
                    process.wait(timeout=DRAIN_GRACE)
                except subprocess.TimeoutExpired:
                    pass
        finally:
            if release_fifo is not None and release_fifo.exists():
                release_fifo.unlink()
        for thread in drains:
            thread.join(timeout=DRAIN_GRACE)
        out, err = ''.join(out_chunks), ''.join(err_chunks)
        if timed_out:
            check(f'{where} produced its observation within {CASE_DEADLINE:.0f}s', False,
                  f'the writer was still running; stdout={out[-400:]!r} '
                  f'stderr={err[-400:]!r} '
                  f'proxy requests={self.proxy.requested_paths()[:8]}')
            dump_row_state(where, process=process, requests=self.proxy.requested_paths())
            return None, out, err
        return process.returncode, out, err

    def reset_patched_files(self, root: pathlib.Path, side: str) -> None:
        """Put every patchable file back to the bytes this side's row starts from.

        A row's second leg runs on the same checkout as its first, so a fault installed for
        one leg must not leak into the next: each writer file is reset from the same source
        the tree was built from -- the frozen oracle for the oracle side, this checkout's
        launcher for the Go side -- and then the case's own patch is applied.
        """
        sources = wt.oracle_sources() if side == 'oracle' else wt.live_sources()
        for relative, origin in sources.items():
            # Only where the file belongs: the Go tree carries the launcher and no shell
            # writer, and creating one would be a path the two sides do not share.
            if (root / relative).exists():
                shutil.copy2(origin, root / relative)
        shutil.copy2(REPOSITORY_ROOT / wt.PUBLISHER, root / wt.PUBLISHER)

    def install_patch(self, row: Row, root: pathlib.Path, name: str) -> None:
        target, patch = PATCHES[name]
        path = root / target
        before = path.read_bytes()
        name = pathlib.Path(target).name
        if name in ORACLE_DIGESTS:
            # SC-5: the oracle's own bytes, before any patch touches them.
            check(f'R{row.name} the oracle {name} carries its frozen digest before the '
                  'patch (SC-5)', hashlib.sha256(before).hexdigest() == ORACLE_DIGESTS[name])
        else:
            # The shared product file: the patched copy is the committed file, not a
            # second engine the row happened to find.
            committed = (REPOSITORY_ROOT / target).read_bytes()
            check(f'R{row.name} the patched {name} is the committed file', before == committed)
        try:
            patched = patch(before.decode())
        except PatchError as error:
            check(f'R{row.name} the patch {name} applies exactly once', False, str(error))
            raise
        path.write_text(patched)
        check(f'R{row.name} the patch {name} rewrote exactly one anchor',
              path.read_text() == patched and path.read_text() != before.decode())


def path_without(workspace: pathlib.Path, go_root: pathlib.Path, omitted: str) -> str:
    """A writer PATH that resolves every tool it starts except OMITTED.

    D13's row needs python3 *absent*, not unexecutable: a PATH that still finds it and is
    then refused by the OS boundary would assert the boundary, not the writer's own
    prerequisite check.
    """
    directory = workspace / 'shims' / f'no-{omitted}'
    directory.mkdir(parents=True, exist_ok=True)
    search = ':'.join(wt.BASE_WRITER_PATH)
    # The oracle's shell writer starts these; the Go writer's own program list is a
    # different question (and `--check` starts nothing at all).
    for tool in wt.ORACLE_WRITER_TOOLS:
        if tool == omitted:
            continue
        resolved = shutil.which(tool, path=search)
        if resolved is None:
            continue
        link = directory / tool
        if not link.exists():
            link.symlink_to(resolved)
    return f'{directory}:{go_root / "bin"}'


def wait_for(path: pathlib.Path, bound: float = SYNC_BOUND, poll: float = 0.02,
             process=None) -> bool:
    """Wait for an observation the run makes, never for one that outlives the run.

    A writer that has already exited will not produce the marker, so its exit ends the wait
    at once: the row then reports the missing observation on its own output instead of
    sitting out the bound.
    """
    give_up = time.monotonic() + bound
    while time.monotonic() < give_up:
        if path.exists():
            return True
        if process is not None and process.poll() is not None:
            return path.exists()
        time.sleep(poll)
    return False


def wait_for_output(chunks: list, needle: str, process, bound: float = SYNC_BOUND,
                    poll: float = 0.02) -> bool:
    """Wait for NEEDLE in the stream a child is writing, or for the child to exit."""
    give_up = time.monotonic() + bound
    while time.monotonic() < give_up:
        if needle in ''.join(chunks):
            return True
        if process.poll() is not None:
            return needle in ''.join(chunks)
        time.sleep(poll)
    return False


def write_fifo(path: pathlib.Path) -> None:
    """Release a paused shell without ever blocking on a reader that is already gone."""
    descriptor = os.open(path, os.O_RDWR)
    try:
        os.write(descriptor, b'\n')
    finally:
        os.close(descriptor)


def read_lines(path: pathlib.Path) -> list[str]:
    if path is None or not path.is_file():
        return []
    return [line for line in path.read_text().splitlines() if line.strip()]


def proposal_of(stream: str, tmpdir: pathlib.Path):
    """The retained proposal a refusal printed, or the one under its TMPDIR."""
    match = re.search(r'proposal retained at (\S+)', stream)
    if match is not None:
        path = pathlib.Path(match.group(1))
        if path.is_dir():
            return path
    if tmpdir is not None and tmpdir.is_dir():
        for entry in sorted(tmpdir.glob('gopls-closure-proposal.*')):
            return entry
    return None


# --- declared checks the rows share -----------------------------------------

def published_both(run: RowRun, expect, *, modes=None) -> None:
    """The six destinations: bytes identical across sides, and the declared modes."""
    modes = PUBLISHED_MODES if modes is None else modes
    if not run.row.compared:
        # A row that declares the tree comparison apart (D6, D14) still compares these six
        # files here, and SC-4's publish floor counts what was compared, not how.
        run.compared_files += len(DESTINATIONS)
    for relative in DESTINATIONS:
        oracle_raw, go_raw = run.oracle.file(relative), run.go.file(relative)
        expect(f'the oracle published {relative}', oracle_raw is not None)
        expect(f'the Go writer published {relative}', go_raw is not None)
        expect(f'{relative} is byte-identical on both sides', oracle_raw == go_raw,
               f'{len(oracle_raw or b"")}B vs {len(go_raw or b"")}B')
        if relative in modes:
            for side, observed in (('oracle', run.oracle), ('Go', run.go)):
                expect(f'the {side} writer gave {relative} mode {modes[relative]:04o}',
                       observed.mode(relative) == modes[relative],
                       f'{observed.mode(relative)}')


def published_no_scratch_paths(run: RowRun, expect) -> None:
    """Published bytes carry none of the strings the normalizer would have replaced."""
    needles = [str(run.oracle.root), os.path.realpath(run.oracle.root),
               str(run.oracle.tmpdir)]
    # The scratch *prefixes* are the mktemp shapes the normalizer matches, not the bare
    # names: THIRD_PARTY_LICENSES names ``script/dev/upgrade-gopls.sh`` in its header, and
    # that is the writer's committed path, not a scratch directory.
    prefixes = [re.compile(r'upgrade-gopls\.publish\.[A-Za-z0-9]{6,}(?![A-Za-z0-9-])'),
                re.compile(r'upgrade-gopls\.[A-Za-z0-9]{6,}(?![A-Za-z0-9-])'),
                re.compile(r'gopls-closure-proposal\.[A-Za-z0-9]{6,}(?![A-Za-z0-9-])')]
    for relative in DESTINATIONS:
        text = (run.oracle.file(relative) or b'').decode('utf-8', 'replace')
        for needle in needles:
            expect(f'{relative} carries no scratch path', needle not in text, needle)
        for prefix in prefixes:
            found = prefix.search(text)
            expect(f'{relative} carries no scratch prefix', found is None,
                   found.group(0) if found is not None else '')


def directories(run: RowRun, expect, *, oracle: bool, go: bool) -> None:
    for name in ('examples/layers/go-dev/data', DATA):
        expect(f'the oracle directory set is as declared for {name}',
               run.oracle.kept(name) == oracle,
               f'{run.oracle.kept(name)}, declared {oracle}')
        expect(f'the Go directory set is as declared for {name}',
               run.go.kept(name) == go, f'{run.go.kept(name)}, declared {go}')


def untouched(run: RowRun, expect, names=DESTINATIONS) -> None:
    for relative in names:
        for side, observed in (('oracle', run.oracle), ('Go', run.go)):
            expect(f'the {side} writer left {relative} untouched',
                   run_unchanged(observed, relative),
                   f'{observed.tree_before.get(relative)} -> '
                   f'{observed.tree_after.get(relative)}')


def restored(run: RowRun, expect, names=DESTINATIONS) -> None:
    for relative in names:
        for side, observed in (('oracle', run.oracle), ('Go', run.go)):
            before = observed.tree_before.get(relative)
            after = observed.tree_after.get(relative)
            if before is None:
                expect(f'the {side} writer created nothing at {relative}', after is None,
                       str(after))
                continue
            expect(f'the {side} writer restored {relative}',
                   after is not None and after[1] == before[1] and after[2] == before[2],
                   f'before {before} after {after}')


def run_unchanged(run: Run, relative: str) -> bool:
    return run.tree_before.get(relative) == run.tree_after.get(relative)


def prints(run: RowRun, expect, kinds, *, oracle: bool = True, go: bool = True) -> None:
    for side, observed, wanted in (('oracle', run.oracle, oracle), ('Go', run.go, go)):
        if not wanted:
            continue
        for kind in kinds:
            expect(f'the {side} side printed a {kind} token',
                   bool(tokens_of_kind(observed.tokes(), kind)),
                   describe(observed.tokes()))


def refuses_with(run: RowRun, expect, text: str, *, oracle: bool = True,
                 go: bool = True) -> None:
    """The side refused, and its own text says why.

    Searched in the normalized streams rather than in one token kind: a refusal is a
    printed sentence, and D15 declares which of the two engines' sentences means it, not
    which token kind carries it.
    """
    for side, observed, wanted in (('oracle', run.oracle, oracle), ('Go', run.go, go)):
        if not wanted:
            continue
        printed = observed.normalized_stdout() + observed.normalized_stderr()
        expect(f'the {side} refusal names {text!r}', text in printed,
               (observed.normalized_stderr() or observed.normalized_stdout())[-300:])


def children_are_the_compiler(run: RowRun, expect, go_root) -> None:
    """§4.4 rule 4: every child the Go run asked for is the resolved `go`."""
    programs = [line.split('\t', 1)[0] for line in run.go.extra.get('children', [])]
    expect('the Go writer asked its runner for a child', len(programs) >= MINIMUM_CHILDREN,
           f'{len(programs)} children')
    expected = str(go_root / 'bin' / 'go')
    strangers = [program for program in programs if program != expected]
    expect('every Go child is the resolved compiler', not strangers, str(strangers[:3]))


def no_surviving_children(run: RowRun, expect) -> None:
    """No child either writer started is still running: nothing names its scratch.

    Asked through the supervisor: this suite runs inside the boundary, where `ps` is an
    unregistered executable the audit hook refuses.
    """
    for side, observed in (('oracle', run.oracle), ('Go', run.go)):
        if observed.supervisor_root is None:
            # A side that never ran (SC-1's stub) has no process table to ask; the row's
            # own expectations carry the red.
            continue
        survivors = wt.request_probe(observed.supervisor_root, str(observed.tmpdir))
        expect(f'the {side} run left no child naming its scratch',
               survivors is not None and not survivors,
               'the supervisor did not answer' if survivors is None else str(survivors[:2]))


def zero_requests(run: RowRun, expect) -> None:
    for side, observed in (('oracle', run.oracle), ('Go', run.go)):
        expect(f'the {side} side asked the proxy for nothing', not observed.requests,
               str(observed.requests[:3]))


def mtimes_unchanged(run: RowRun, expect, before: dict) -> None:
    """The no-touch rows: neither writer rewrote a destination or its directories."""
    names = DESTINATIONS + ('examples/layers/go-dev/data', DATA)
    expect('the row captured the pre-run mtimes', all(side in before
                                                      for side in ('oracle', 'go')),
           str(sorted(before)))
    for side in ('oracle', 'go'):
        observed = run.side(side)
        names_for_side = [name for name in names if (observed.root / name).exists()]
        after = wt.mtimes(observed.root, names_for_side)
        expected = before[side]
        expect(f'the {side} writer changed no mtime',
               {name: after[name] for name in after} ==
               {name: expected[name] for name in after if name in expected},
               f'before {expected} after {after}')


def touched_by_neither(run: RowRun, expect) -> None:
    """D2's row publishes nothing on either side, so both trees are as they were."""
    for relative in DESTINATIONS:
        for side, observed in (('oracle', run.oracle), ('Go', run.go)):
            expect(f'the {side} writer left {relative} untouched',
                   run_unchanged(observed, relative),
                   f'{observed.tree_before.get(relative)} -> '
                   f'{observed.tree_after.get(relative)}')


def restored_mtimes(run: RowRun, expect) -> None:
    """D10, two-sided: the oracle keeps the original mtime, the Go writer's is the
    restore time."""
    before = run.reminder.get('mtimes', {})
    names = DESTINATIONS + ('examples/layers/go-dev/data', DATA)
    expect('the row captured the pre-run mtimes', all(side in before
                                                      for side in ('oracle', 'go')),
           str(sorted(before)))
    for side in ('oracle', 'go'):
        observed = run.side(side)
        after = wt.mtimes(observed.root, names)
        expected = before.get(side, {})
        if side == 'oracle':
            differing = [name for name in names
                         if name in expected and after.get(name) != expected[name]]
            expect('the oracle restored every mtime with the file (cp -p)', not differing,
                   str(differing[:3]))
        else:
            restored = [name for name in names
                        if name in expected and expected[name] >= 0
                        and after.get(name) != expected[name]]
            expect('the Go writer’s restore time differs from the original mtime (D10)',
                   restored, 'no destination changed its mtime')


def retained_recovery(run: RowRun, expect) -> None:
    """Both sides retained a recovery record, and their declared layouts are D4's."""
    for side, observed, name in (('oracle', run.oracle, '<WORK>'),
                                 ('Go', run.go, '<PUBWORK>')):
        entries = sorted(observed.tmp_after)
        expect(f'the {side} writer retained a recovery record',
               any(entry.endswith('/recovery.json') for entry in entries),
               str(entries[:6]))
        if side == 'oracle':
            expect('the oracle retained its backups under publish-backup',
                   any(entry.startswith('upgrade-gopls.publish.') is False and
                       '/publish-backup/' in entry for entry in entries),
                   str(entries[:6]))
            expect('the oracle recorded completed backups',
                   any(entry.endswith('/publish-backup/.complete') for entry in entries),
                   str(entries[:6]))
            expect('the oracle retained its staged closure',
                   any(entry.endswith('/stage/gopls-closure/go.mod') for entry in entries),
                   str(entries[:6]))
        else:
            expect('the Go writer retained its backups under backup/',
                   any('/backup/' in entry for entry in entries), str(entries[:6]))
            expect('the Go writer recorded completed backups',
                   any(entry.endswith('/backup/.complete') for entry in entries),
                   str(entries[:6]))
            expect('the Go writer retained its staged closure',
                   any('/staged/' in entry for entry in entries), str(entries[:6]))


def proposal_complete(run: Run):
    """A retained proposal still holds its five files and the Dockerfile."""
    path = run.extra.get('proposal')
    if path is None:
        return False
    root = pathlib.Path(path)
    names = sorted(entry.name for entry in (root / 'gopls-closure').glob('*'))
    return names == sorted(['go.mod', 'go.sum', 'gopls.go.mod', 'THIRD_PARTY_LICENSES',
                            'pin.proposal.json']) and (root / 'Dockerfile').is_file()


def recovery_json_parse(run: RowRun, expect) -> None:
    """D5: the oracle writes a hand-built record, the Go writer a JSON-encoded one."""
    oracle_record = first_retained(run.oracle, 'recovery.json')
    go_record = first_retained(run.go, 'recovery.json')
    expect('the oracle retained a recovery record', oracle_record is not None)
    expect('the Go writer retained a recovery record', go_record is not None)
    if oracle_record is not None:
        raw = oracle_record.read_text()
        try:
            json.loads(raw)
            parsed = True
        except ValueError:
            parsed = False
        expect('the oracle record is not valid JSON with a quoted TMPDIR (D5)', not parsed,
               raw[:200])
    if go_record is not None:
        raw = go_record.read_text()
        try:
            document = json.loads(raw)
            parsed = True
        except ValueError:
            document, parsed = None, False
        expect('the Go record is valid JSON with a quoted TMPDIR (D5)', parsed, raw[:200])
        if parsed:
            # The path is compared after decoding: `json.dumps` would re-escape the quote
            # and the record's own escaping is the thing under test.
            expect('the Go record escapes the scratch path',
                   any(str(run.go.tmpdir) in value for value in json_strings(document)),
                   str(document)[:300])


def json_strings(document):
    """Every string value in a decoded JSON document, keys included."""
    if isinstance(document, dict):
        for key, value in document.items():
            yield str(key)
            yield from json_strings(value)
    elif isinstance(document, list):
        for value in document:
            yield from json_strings(value)
    elif isinstance(document, str):
        yield document


def first_retained(run: Run, name: str):
    for entry in sorted(run.tmp_after):
        if entry.endswith('/' + name):
            return run.tmpdir / entry
    return None


def stop_names(run: RowRun, expect, *, oracle: bool = True, go: bool = True) -> None:
    """The STOP sentence each engine prints, and the material each one tells you to recover.

    D4: the shell writer keeps one work directory; the Go writer keeps its publication work
    directory and the invocation scratch, and names both.
    """
    expected = {
        'oracle': ('STOP: recover <TMP>/<WORK> before further edits/builds/commits',),
        'Go': ('STOP: recover <TMP>/<PUBWORK> together with <TMP>/<WORK> before further '
               'edits/builds/commits',),
    }
    for side, observed, wanted in (('oracle', run.oracle, oracle), ('Go', run.go, go)):
        if not wanted:
            continue
        printed = (observed.normalized_stdout() + observed.normalized_stderr()).splitlines()
        found = [line for line in printed if line.startswith('STOP: ')]
        expect(f'the {side} STOP sentence is its declared one', found == list(expected[side]),
               str(found))


def rerun_hint(run: RowRun, expect) -> None:
    """D16: each engine's retained-proposal hint is its own invocation grammar."""
    oracle = run.oracle.normalized_stderr().splitlines()
    go = run.go.normalized_stderr().splitlines()
    expect('the oracle rerun hint is a wrapped shell command (D16)',
           any(line.startswith('    bash ') and line.endswith('\\') for line in oracle) and
           any(line.startswith('      --proposal <TMP>/<PROPOSAL>') for line in oracle),
           str(oracle[-2:]))
    expect('the Go rerun hint is one command line (D16)',
           any(line.startswith('    avm-pin gopls-upgrade --root') and
               '--proposal <TMP>/<PROPOSAL>' in line for line in go), str(go[-1:]))


def usage_named(run: RowRun, expect) -> None:
    """D12: each side's grammar line names its own entry point."""
    for side, observed, name in (('oracle', run.oracle, 'upgrade-gopls.sh'),
                                 ('Go', run.go, 'gopls-upgrade')):
        text = observed.stdout + observed.stderr
        expect(f'the {side} usage names {name}', name in text, text[:200])


# D17: the next-gates hint, declared whole per side. The oracle's block names the Python
# tools; the Go writer's names the Go commands. The lines are dropped from the token
# stream (MAPPING) and each side is asserted against its own block here, so the difference
# is declared rather than tolerated.
GATE_HINTS = {
    'oracle': (
        '  bash script/dev/upgrade-gopls.sh --check',
        '  python3 examples/layers/go-dev/gopls_closure.py check \\',
        '    examples/layers/go-dev/data/gopls-closure --expect-gopls VERSION '
        '--expect-go GOVERSION',
        '  python3 script/dev/gopls-closure-update.py compare PROPOSAL_DIR DATA_DIR',
        '  python3 script/test/gopls-closure-pins.py --go-root PATH',
        '  python3 script/test/gopls-closure-maintenance.py --go-root PATH',
        '  bash script/test/example-layers.sh --self-test',
        '  bash script/test/contracts.sh',
    ),
    'go': (
        '  avm-pin gopls-upgrade --root "$PWD" --check',
        '  go test -count=1 ./internal/publication/... ./internal/goplsstage/... '
        './internal/goplswriter/...',
        '  bash script/test/contracts.sh',
    ),
}
GATE_INTRO = 'Next gates for this change:'


def gate_block(stdout: str) -> tuple[str, ...]:
    """The indented lines after the gates intro, up to the first unindented one."""
    lines = stdout.splitlines()
    if GATE_INTRO not in lines:
        return ()
    block = []
    for line in lines[lines.index(GATE_INTRO) + 1:]:
        if not line.startswith('  '):
            break
        block.append(line)
    return tuple(block)


def declared_gates(run: RowRun, expect) -> None:
    """D17, witnessed by R01: each side prints its own declared gate list, once."""
    for side, observed in (('oracle', run.oracle), ('Go', run.go)):
        found = gate_block(observed.stdout)
        expect(f'the {side} next-gates hint is its declared one (D17)',
               found == GATE_HINTS[side.lower()], f'{list(found)}')


# --- the row table ----------------------------------------------------------

def rows(go_root: pathlib.Path, workspace: pathlib.Path) -> list[Row]:
    """The plan's §5.3 table, in its order. Every row is declared here; none is
    conditional, so a row that cannot run is an error rather than a skip."""

    def proposal(ctx, side, row_name):
        path = ctx.runs[row_name][-1].side(side).extra.get('proposal')
        if path is None:
            raise SystemExit(f'gopls-writer-parity: {row_name} retained no proposal for the '
                             f'{side} side, so this row cannot bind to one')
        return path

    def bound_arguments(ctx, side, case):
        return ['v0.0.3', *REVIEW, '--proposal', str(proposal(ctx, side, 'R04'))]

    def drifted_arguments(ctx, side, case):
        return ['v0.0.3', *REVIEW, '--proposal', str(proposal(ctx, side, 'R04'))]

    def missing_arguments(ctx, side, case):
        return ['v0.0.3', *REVIEW, '--proposal', '/nonexistent']

    def drift_proposals(ctx, row, oracle_seed, go_seed):
        for previous in ctx.runs['R04']:
            for observed in (previous.oracle, previous.go):
                path = observed.extra.get('proposal')
                if path is None:
                    continue
                go_sum = pathlib.Path(path) / 'gopls-closure' / 'go.sum'
                go_sum.write_bytes(go_sum.read_bytes() + b'\n')

    def partial_state(ctx, row, oracle_seed, go_seed):
        for seed in (oracle_seed, go_seed):
            directory = seed.root / DATA
            directory.mkdir(parents=True, exist_ok=True)
            (directory / 'go.mod').write_text('module golang.org/x/tools/gopls\n')

    def empty_data_directory(ctx, row, oracle_seed, go_seed):
        for seed in (oracle_seed, go_seed):
            (seed.root / DATA).parent.mkdir(parents=True, exist_ok=True)

    def symlinked_ancestor(ctx, row, oracle_seed, go_seed):
        # One target for the row, not one per side: `entries` records a symlink's target
        # string, and a per-side name would be a difference in the path set that the row
        # did not declare (a symlink's target is not a published byte).
        target = oracle_seed.root.parent.parent / 'symlink-target'
        target.mkdir(exist_ok=True)
        for seed in (oracle_seed, go_seed):
            (seed.root / DATA).parent.symlink_to(target, target_is_directory=True)

    def two_slots(ctx, row, oracle_seed, go_seed):
        for seed in (oracle_seed, go_seed):
            (seed.root / DOCKERFILE).write_text(
                wt.dockerfile_text(fixture_module.PINNED_GO) +
                'ARG GOPLS_VERSION=v0.0.1\n')

    def mismatched_slot(ctx, row, oracle_seed, go_seed):
        for seed in (oracle_seed, go_seed):
            (seed.root / DOCKERFILE).write_text(
                f'ARG GO_VERSION={fixture_module.PINNED_GO}\nFROM fixture\n'
                'ARG GOPLS_VERSION=v0.0.9\n')

    def changed_pin(ctx, row, oracle_seed, go_seed):
        """One byte of pin.json, and the file is still JSON.

        A truncation would make both engines report a *parse* error (two library texts,
        D15's problem rather than the closure's): the row is about bytes that drifted, so
        the mutation keeps the record parseable and changes its digest.
        """
        for seed in (oracle_seed, go_seed):
            path = seed.root / DATA / 'pin.json'
            record = json.loads(path.read_text())
            # The recorded digest of go.mod, one hex character changed: the record stays
            # valid JSON, so the refusal under test is the drift check and not a parse error.
            digest = record['files']['go.mod']
            flipped = ('0' if digest[0] != '0' else '1') + digest[1:]
            text = path.read_text().replace(f'"go.mod": "{digest}"',
                                            f'"go.mod": "{flipped}"', 1)
            assert flipped != digest and f'"go.mod": "{flipped}"' in text
            path.write_text(text)

    def tree_scratch(ctx, row, oracle_seed, go_seed):
        for seed in (oracle_seed, go_seed):
            (seed.root / 'scratch').mkdir(exist_ok=True)

    def remember_mtimes(ctx, row, oracle_seed, go_seed, label=''):
        names = DESTINATIONS + ('examples/layers/go-dev/data', DATA)
        ctx.scratch[f'R{row.name}/{label}'] = {
            'mtimes': {side: wt.mtimes(seed.root, names)
                       for side, seed in (('oracle', oracle_seed), ('go', go_seed))}}

    def remember_mtimes_case(label):
        def prepare(ctx, row, oracle_seed, go_seed):
            remember_mtimes(ctx, row, oracle_seed, go_seed, label)
        return prepare

    def append_to_dockerfile(root):
        """R09's committed-input change, made while the run is held in staging."""
        def apply():
            path = root / DOCKERFILE
            path.write_text(path.read_text() + '# changed while staging\n')
        return apply

    def published_checks(run, expect):
        published_both(run, expect)
        published_no_scratch_paths(run, expect)
        directories(run, expect, oracle=True, go=True)
        prints(run, expect, ('report-published', 'proposal-intro'))
        expect('the report names the six destinations',
               len(tokens_of_kind(run.oracle.tokes(), 'report-destination')) == 6 and
               len(tokens_of_kind(run.go.tokes(), 'report-destination')) == 6,
               f'{len(tokens_of_kind(run.oracle.tokes(), "report-destination"))} / '
               f'{len(tokens_of_kind(run.go.tokes(), "report-destination"))}')

    def first_adoption_checks(run, expect):
        published_checks(run, expect)
        declared_gates(run, expect)
        children_are_the_compiler(run, expect, go_root)

    def rollback_checks(run, expect):
        """R10: the checkout is byte-identical to the pre-run tree on both sides."""
        restored(run, expect)
        directories(run, expect, oracle=True, go=True)
        prints(run, expect, ('diagnostic', 'oracle-diagnostic'), oracle=True, go=True)

    def retained_backups(run, expect, *, oracle=True, go=True) -> None:
        """D4: both writers kept a numbered backup of every destination, under its own name."""
        for side, observed, name, wanted in (('oracle', run.oracle, 'publish-backup',
                                              oracle),
                                             ('Go', run.go, 'backup', go)):
            if not wanted:
                continue
            kept = sorted(entry.split('/', 1)[1] for entry in observed.tmp_after
                          if '/' in entry and
                          entry.split('/', 1)[1].startswith(name + '/'))
            expect(f'the {side} writer retained its backups under {name} (D4)', bool(kept),
                   str(sorted(observed.tmp_after)[:6]))

    table = [
        Row('01', 'first adoption', arguments=['v0.0.1', *REVIEW], oracle_status=0,
            go_status=0, publishes=True, checks=[first_adoption_checks]),

        Row('02', 'retry after a failed first adoption', arguments=['v0.0.1', *REVIEW],
            oracle_status=1, go_status=1, publishes=True,
            cases=[
                {'label': 'leg1', 'patch': 'fail-last-destination',
                 'seams': 'fail-write=5',
                 'checks': [lambda run, expect: untouched(run, expect),
                            lambda run, expect: directories(run, expect, oracle=False,
                                                           go=False),
                            lambda run, expect: prints(run, expect, ('publish-failed',)),
                            lambda run, expect: expect(
                                'the Go writer attempted at least one copy',
                                bool(run.go.extra.get('copies')),
                                str(run.go.extra.get('copies')))]},
                {'label': 'leg2', 'oracle_status': 0, 'go_status': 0,
                 'checks': [first_adoption_checks]},
            ]),

        Row('03', 'no-touch repeat', copy_from='R01', arguments=['v0.0.1'],
            oracle_status=0, go_status=0,
            cases=[{'label': '', 'prepare': remember_mtimes}],
            checks=[lambda run, expect: prints(run, expect, ('report-unchanged',)),
                    lambda run, expect: untouched(run, expect),
                    lambda run, expect: mtimes_unchanged(
                        run, expect, run.reminder.get('mtimes', {}))]),

        Row('04', 'review required', copy_from='R01', arguments=['v0.0.3'],
            oracle_status=1, go_status=1,
            # The retained proposal is the row's subject, so both writers keep it.
            retains=('oracle', 'go'),
            checks=[lambda run, expect: prints(run, expect, ('proposal-retained',
                                                             'proposal-hint')),
                    rerun_hint,
                    lambda run, expect: refuses_with(
                        run, expect, 'module-channel determination requires renewed review'),
                    lambda run, expect: untouched(run, expect)]),

        Row('05', 'renewal bound to its proposal', copy_from='R04',
            oracle_status=0, go_status=0, arguments_fn=bound_arguments, publishes=True,
            checks=[published_checks,
                    # D16: the shell stager says it bound the supplied proposal; the Go
                    # writer carries the fact in its result and prints nothing, so the
                    # oracle's own line is asserted where the difference is declared.
                    lambda run, expect: expect(
                        'the oracle reported the proposal bind (D16)',
                        'proposal bound: the staged bytes equal the retained proposal'
                        in run.oracle.stdout, run.oracle.stdout[-200:]),
                    lambda run, expect: expect(
                        'the Go writer reported no proposal bind (D16)',
                        'proposal bound' not in run.go.stdout + run.go.stderr)]),

        # R06 is the *normal* drift path: the renewal runs from R04's un-published result,
        # so the drifted proposal is checked before any no-op route exists (R07 is that
        # route, and D2 is the difference it declares).
        Row('06', 'proposal drift', copy_from='R04', arguments_fn=drifted_arguments,
            oracle_status=1, go_status=1,
            cases=[{'label': '', 'prepare': drift_proposals,
                    'checks': [lambda run, expect: refuses_with(
                        run, expect,
                        'the reviewed proposal changed since it was retained: go.sum'),
                        lambda run, expect: untouched(run, expect)]}]),

        Row('07', 'proposal drift on the no-op route (D2)', copy_from='R05',
            oracle_status=0, go_status=1, arguments_fn=drifted_arguments,
            # D2 is a difference of both status and text: the oracle publishes nothing and
            # reports the no-op, the Go writer refuses the drifted proposal. The row's own
            # expectations carry the evidence, so the token sequences are declared apart.
            equal_tokens=False,
            checks=[lambda run, expect: prints(run, expect, ('report-unchanged',),
                                               go=False),
                    lambda run, expect: refuses_with(
                        run, expect,
                        'the reviewed proposal changed since it was retained: go.sum',
                        oracle=False),
                    lambda run, expect: touched_by_neither(run, expect)]),

        Row('08', 'supplied proposal missing on the no-op route', copy_from='R05',
            oracle_status=1, go_status=1, arguments_fn=missing_arguments,
            checks=[lambda run, expect: refuses_with(run, expect,
                                                     '--proposal is not a directory'),
                    lambda run, expect: untouched(run, expect)]),

        Row('09', 'a destination changed during staging', copy_from='R01',
            arguments=['v0.0.3', *REVIEW], oracle_status=1, go_status=1,
            hold=(fixture_module.ROOT, 'v0.0.3', 'zip'), mutate=append_to_dockerfile,
            checks=[lambda run, expect: refuses_with(
                run, expect, 'a destination changed during staging; rerun the upgrade'),
                lambda run, expect: expect(
                    'the change made during staging survived on both sides',
                    (run.oracle.file(DOCKERFILE) or b'').endswith(b'# changed while staging\n')
                    and (run.go.file(DOCKERFILE) or b'').endswith(
                        b'# changed while staging\n'),
                    'the Dockerfile lost the edit'),
                # R09 starts from R01's result, so "nothing was published" means every
                # destination is the byte it started as -- the Dockerfile's own edit
                # excepted, which the check above asserts survived.
                lambda run, expect: untouched(
                    run, expect, tuple(name for name in DESTINATIONS
                                       if name != DOCKERFILE))]),

        Row('10', 'complete rollback', copy_from='R01', arguments=['v0.0.3', *REVIEW],
            patch='truncate-then-fail', go_seams='fail-write=3',
            oracle_status=1, go_status=1,
            cases=[{'label': '', 'prepare': remember_mtimes_case(''),
                    'checks': [rollback_checks, restored_mtimes]}]),

        Row('11', 'partial (incomplete) rollback', copy_from='R10',
            arguments=['v0.0.3', *REVIEW], patch='truncate-and-break-rollback',
            go_seams='fail-write=3,fail-restore=0', oracle_status=3, go_status=3,
            retains=('oracle', 'go'),
            checks=[stop_names,
                    stop_names,
                    lambda run, expect: retained_recovery(run, expect)]),

        Row('12', 'owned directories the run did not create (D6)', arguments=['v0.0.1',
                                                                             *REVIEW],
            patch='fail-last-destination', go_seams='fail-write=5',
            oracle_status=1, go_status=1,
            # D6 is exactly a difference in the path set: the oracle rmdirs a candidate
            # directory it did not create, the Go writer removes only its own. The row's
            # `directories` check carries that, so the tree equality is declared apart.
            compared=False,
            cases=[{'label': '', 'prepare': empty_data_directory,
                    'checks': [lambda run, expect: directories(run, expect, oracle=False,
                                                               go=True),
                               lambda run, expect: untouched(run, expect)]}]),

        Row('13a', 'signal while staging', copy_from='R01', arguments=['v0.0.3', *REVIEW],
            hold=(fixture_module.ROOT, 'v0.0.3', 'zip'), signal_at='hold',
            oracle_status=143, go_status=143,
            # D15: the Go writer says what the signal interrupted; the shell writer, whose
            # staging child is the one that dies, has no line to print. Each side's stream is
            # asserted directly, so the sequence is declared apart.
            equal_tokens=False,
            # The signal is delivered the instant the held request arrives, so the *set* of
            # objects each stager had asked for by then is its own order, not a rule: on
            # Linux the Go stager had asked for the held release and nothing else, on darwin
            # for three more. The per-side floors stay and the held request is asserted
            # below; the full set is R01's subject, where both sides run to completion.
            same_requests=False,
            checks=[lambda run, expect: untouched(run, expect),
                    lambda run, expect: no_surviving_children(run, expect),
                    lambda run, expect: expect(
                        'both sides asked the proxy for the release this row held',
                        all(f'/{fixture_module.ROOT}/@v/v0.0.3.zip'
                            in module_requests(side.requests)
                            for side in (run.oracle, run.go)),
                        f'oracle {sorted(module_requests(run.oracle.requests))} '
                        f'Go {sorted(module_requests(run.go.requests))}'),
                    lambda run, expect: expect(
                        'the Go writer reported what the signal interrupted (D15)',
                        'interrupted before publication; sources unchanged'
                        in run.go.normalized_stdout() + run.go.normalized_stderr(),
                        run.go.normalized_stderr()[-200:]),
                    lambda run, expect: expect(
                        'the oracle printed no diagnostic of its own (D15)',
                        not [line for line in (run.oracle.normalized_stdout() +
                                               run.oracle.normalized_stderr()).splitlines()
                             if line.startswith('error:')],
                        run.oracle.normalized_stderr()[-200:])]),

        Row('13b', 'signal in the backup phase (D3)', copy_from='R01',
            arguments=['v0.0.3', *REVIEW], patch='pause-after-backup-2',
            go_seams='pause-at=backup:2', signal_at='pause',
            oracle_status=3, go_status=143, retains=('oracle',),
            # D3 is a difference of both status and text: the oracle keeps its recovery
            # material and says so, the Go writer keeps nothing and prints no STOP.
            equal_tokens=False,
            checks=[lambda run, expect: untouched(run, expect),
                    lambda run, expect: prints(run, expect, ('pause-observed',
                                                             'interrupted-before-'
                                                             'publication')),
                    lambda run, expect: stop_names(run, expect, go=False)]),

        Row('13c', 'signal mid-copy', copy_from='R01', arguments=['v0.0.3', *REVIEW],
            patch='pause-after-copy-2', go_seams='pause-at=publish:2', signal_at='pause',
            oracle_status=143, go_status=143, retains=('oracle', 'go'),
            checks=[lambda run, expect: restored(run, expect),
                    retained_backups]),

        Row('13d', 'signal after the copies, before the outcome', copy_from='R01',
            arguments=['v0.0.3', *REVIEW], patch='pause-after-published',
            go_seams='pause-at=returned', signal_at='pause', oracle_status=3, go_status=3,
            publishes=True, retains=('oracle', 'go'),
            checks=[lambda run, expect: published_both(run, expect),
                    lambda run, expect: retained_recovery(run, expect)]),

        Row('13e', 'signal after the outcome, before the report', copy_from='R01',
            arguments=['v0.0.3', *REVIEW], patch='pause-after-decided',
            go_seams='pause-at=decided', signal_at='pause', oracle_status=3, go_status=3,
            publishes=True, retains=('oracle', 'go'),
            checks=[lambda run, expect: published_both(run, expect),
                    lambda run, expect: retained_recovery(run, expect),
                    lambda run, expect: expect(
                        'neither side claimed the publication succeeded',
                        not tokens_of_kind(run.oracle.tokes(), 'report-published') and
                        not tokens_of_kind(run.go.tokes(), 'report-published'),
                        describe(run.go.tokes()))]),

        Row('13f', 'signal during post-commit cleanup (D8)', copy_from='R01',
            arguments=['v0.0.3', *REVIEW], go_seams='pause-at=cleanup',
            patch='pause-before-cleanup', signal_at='cleanup',
            oracle_status=3, go_status=0, publishes=True, retains=('oracle',),
            equal_tokens=False,
            checks=[lambda run, expect: published_both(run, expect),
                    lambda run, expect: prints(run, expect, ('pause-observed',)),
                    lambda run, expect: prints(run, expect, ('stop-recover', 'undecided'),
                                               go=False),
                    lambda run, expect: prints(run, expect, ('report-published',),
                                               oracle=False)]),

        Row('13g', 'signal during refusal cleanup (D9)', copy_from='R04',
            arguments=['v0.0.3'], go_seams='pause-at=cleanup',
            patch='pause-before-cleanup', signal_at='cleanup',
            oracle_status=143, go_status=1, retains=('oracle', 'go'),
            # D9: the shell writer answers a signal during refusal cleanup (143); the Go
            # writer has no transaction window there -- it has already decided -- so its
            # signal lands on a run that is already exiting and nothing changes (1).
            signalled=('oracle',), equal_tokens=False,
            checks=[lambda run, expect: expect(
                'the oracle kept its retained proposal',
                proposal_complete(run.oracle), str(run.oracle.extra.get('proposal'))),
                lambda run, expect: expect(
                    'the Go writer kept its retained proposal',
                    proposal_complete(run.go), str(run.go.extra.get('proposal'))),
                lambda run, expect: prints(run, expect, ('pause-observed',),
                                           go=False),
                lambda run, expect: expect(
                    'the Go writer printed no pause observation (D9)',
                    'avm-pin-fixture: paused at' not in
                    run.go.normalized_stdout() + run.go.normalized_stderr())]),

        Row('14a', 'offline --check', copy_from='R01', arguments=['--check'],
            oracle_status=0, go_status=0, compares_requests=False,
            cases=[{'label': '', 'prepare': remember_mtimes,
                    'checks': [lambda run, expect: prints(run, expect,
                                                          ('check-verified', 'check-gopls',
                                                           'check-go')),
                               lambda run, expect: zero_requests(run, expect),
                               lambda run, expect: mtimes_unchanged(
                                   run, expect, run.reminder['mtimes'])]}]),

        Row('14b', 'offline --check with one changed byte', copy_from='R01',
            arguments=['--check'], oracle_status=1, go_status=1, compares_requests=False,
            cases=[{'label': '', 'prepare': changed_pin,
                    'checks': [lambda run, expect: zero_requests(run, expect)]}]),

        Row('14c', 'offline --check against a mismatched Dockerfile slot', copy_from='R01',
            arguments=['--check'], oracle_status=1, go_status=1, compares_requests=False,
            cases=[{'label': '', 'prepare': mismatched_slot,
                    'checks': [lambda run, expect: zero_requests(run, expect)]}]),

        Row('14d', 'VERSION --check (D1)', copy_from='R01', arguments=['v0.0.1', '--check'],
            oracle_status=0, go_status=2, compares_requests=False,
            # D1: the shell writer runs the check, the Go writer reports the usage. The
            # row's own expectations are the evidence; the sequences cannot match.
            equal_tokens=False,
            checks=[lambda run, expect: prints(run, expect, ('check-verified',), go=False),
                    lambda run, expect: expect(
                        'the Go writer answered with its usage text and status 2 (D1)',
                        run.go.status == 2 and 'usage: gopls-upgrade --root' in
                        run.go.normalized_stderr(), run.go.normalized_stderr()[:200]),
                    lambda run, expect: zero_requests(run, expect)]),

        Row('14e', '--check without python3 on PATH (D13)', copy_from='R01',
            arguments=['--check'], oracle_status=1, go_status=0, compares_requests=False,
            oracle_env={'PATH': path_without(workspace, go_root, 'python3')},
            # D13: the shell writer needs python3 on PATH and refuses without it; the Go
            # writer needs nothing and verifies the closure. The two streams cannot match.
            equal_tokens=False,
            checks=[lambda run, expect: zero_requests(run, expect),
                    lambda run, expect: prints(run, expect, ('missing-prerequisite',),
                                               go=False),
                    lambda run, expect: expect(
                        'the oracle named python3 as the missing prerequisite (D13)',
                        texts_of(run.oracle.tokes(), 'missing-prerequisite') == ['python3'],
                        run.oracle.stderr[-200:]),
                    lambda run, expect: prints(run, expect, ('check-verified',),
                                               oracle=False)]),

        Row('15', 'argv', oracle_status=2, go_status=2, compared=True,
            compares_requests=False,
            cases=[{'label': 'missing version', 'oracle': [], 'go': []},
                   {'label': 'inexact version', 'oracle': ['v1.2'], 'go': ['v1.2']},
                   {'label': 'reviewer alone', 'oracle': ['v0.0.1', '--reviewer', 'x'],
                    'go': ['v0.0.1', '--reviewer', 'x']},
                   {'label': 'bad date',
                    'oracle': ['v0.0.1', '--review-determination', '02/01/2026',
                               '--reviewer', 'x'],
                    'go': ['v0.0.1', '--review-determination', '02/01/2026', '--reviewer',
                           'x']},
                   {'label': 'in CI', 'oracle': ['v0.0.1'], 'go': ['v0.0.1'],
                    'oracle_env': {'GITHUB_ACTIONS': 'true'},
                    'go_env': {'GITHUB_ACTIONS': 'true'}},
                   {'label': 'unknown option', 'oracle': ['v0.0.1', '--bogus'],
                    'go': ['v0.0.1', '--bogus']}],
            # A malformed invocation is the usage text on both sides (D12's text is
            # mapped line by line); a malformed *value* is the one refusal sentence both
            # engines print, which is why `usage_named` belongs to the usage cases only.
            case_checks={'*': [lambda run, expect: zero_requests(run, expect),
                               lambda run, expect: untouched(run, expect)],
                         'missing version': [usage_named],
                         'reviewer alone': [usage_named],
                         'unknown option': [usage_named],
                         'inexact version': [
                             lambda run, expect: refuses_with(
                                 run, expect,
                                 'a version other than exact vX.Y.Z: v1.2')],
                         'bad date': [
                             lambda run, expect: refuses_with(
                                 run, expect,
                                 'a review date other than YYYY-MM-DD: 02/01/2026')],
                         'in CI': [
                             lambda run, expect: refuses_with(
                                 run, expect,
                                 'GitHub Actions; pin maintenance is maintainer-host '
                                 'work')]}),

        Row('16', 'scratch base', oracle_status=1, go_status=1, compares_requests=False,
            cases=[{'label': 'inside the tree', 'oracle': ['v0.0.1', *REVIEW],
                    'go': ['v0.0.1', *REVIEW], 'prepare': tree_scratch,
                    'oracle_tmpdir_in_tree': 'scratch', 'go_tmpdir_in_tree': 'scratch'},
                   {'label': 'relative', 'oracle': ['v0.0.1', *REVIEW],
                    'go': ['v0.0.1', *REVIEW], 'oracle_tmpdir_literal': 'relative-tmp',
                    'go_tmpdir_literal': 'relative-tmp'}],
            case_checks={'*': [lambda run, expect: refuses_with(
                run, expect, 'TMPDIR'), lambda run, expect: zero_requests(run, expect),
                lambda run, expect: untouched(run, expect)]}),

        Row('17', 'partial pinned state', arguments=['v0.0.1', *REVIEW], oracle_status=1,
            go_status=1, compares_requests=False,
            cases=[{'label': '', 'prepare': partial_state,
                    'checks': [lambda run, expect: refuses_with(
                        run, expect, 'partial or unrecognized gopls closure data'),
                        lambda run, expect: expect(
                            'the oracle named the missing input (D16)',
                            'gopls-closure-update: missing input: go.sum'
                            in run.oracle.normalized_stdout() +
                            run.oracle.normalized_stderr(),
                            run.oracle.normalized_stdout()[-200:])]}]),

        Row('18', 'symlinked ancestor', arguments=['v0.0.1', *REVIEW], oracle_status=1,
            go_status=1, compares_requests=False,
            cases=[{'label': '', 'prepare': symlinked_ancestor,
                    'checks': [lambda run, expect: refuses_with(
                        run, expect, 'symlinked destination ancestor'),
                        lambda run, expect: expect(
                            'the symlink target stayed empty',
                            not list((run.oracle.root.parent.parent /
                                      'symlink-target').iterdir()),
                            'the target gained entries')]}]),

        Row('19', 'Dockerfile slot', arguments=['v0.0.1', *REVIEW], oracle_status=1,
            go_status=1, compares_requests=False,
            cases=[{'label': '', 'prepare': two_slots,
                    'checks': [lambda run, expect: refuses_with(
                        run, expect, 'expected exactly one ARG GOPLS_VERSION line'),
                        lambda run, expect: prints(
                            run, expect, ('dockerfile-slot',))]}]),

        # R11 with a quote in TMPDIR (D5), so it needs R11's two faults: the truncated
        # destination and the refused rollback that leaves a recovery record to write.
        Row('20', 'recovery JSON escaping (D5)', copy_from='R01',
            arguments=['v0.0.3', *REVIEW], patch='truncate-and-break-rollback',
            go_seams='fail-write=3,fail-restore=0', oracle_status=3, go_status=3,
            retains=('oracle', 'go'), tmpdir_quote=True,
            checks=[lambda run, expect: recovery_json_parse(run, expect)]),

        Row('21', 'new-file mode under a restrictive umask (D14)', arguments=['v0.0.1',
                                                                            *REVIEW],
            oracle_status=0, go_status=0, umask=0o077, publishes=True,
            # D14: `cp` creates files with mode & ~umask (0600 here); the Go writer creates
            # 0644 whatever the umask. The bytes are compared, the modes are declared per
            # side, so the path set cannot be equal and is declared apart.
            compared=False,
            checks=[lambda run, expect: published_both(run, expect, modes={}),
                # D14 is about files `cp` *creates*: the five closure files are new, so
                # they get mode & ~umask; the Dockerfile already exists and keeps 0644 on
                # both sides.
                lambda run, expect: expect(
                    'the oracle created its closure files 0600 under umask 077 (D14)',
                    all(run.oracle.mode(relative) == 0o600 for relative in CREATED),
                    str([(relative, run.oracle.mode(relative)) for relative in CREATED])),
                lambda run, expect: expect(
                    'the oracle kept the existing Dockerfile 0644 (D14)',
                    run.oracle.mode(DOCKERFILE) == 0o644, str(run.oracle.mode(DOCKERFILE))),
                lambda run, expect: expect(
                    'the Go writer published 0644 files under umask 077 (D14)',
                    all(run.go.mode(relative) == 0o644 for relative in DESTINATIONS),
                    str([(relative, run.go.mode(relative)) for relative in DESTINATIONS]))]),
    ]
    return table


# --- self-controls ----------------------------------------------------------

def stub_control(runs: list[RowRun]) -> None:
    """SC-1: the same comparison, with a do-nothing writer on the Go side, is red.

    The row is replaced, not only the side token stream: a row whose evidence lives in its
    own declared expectations (a usage line, a retained proposal) has to redden too, or a
    do-nothing writer would pass it. So the comparison runs over a RowRun whose Go side is
    the stub, which is what "the same comparison" means.
    """
    for run in runs:
        stub = StubSide(run.oracle)
        clone = RowRun(run.row, run.label, run.oracle, stub, run.reminder)
        try:
            failures = compare(clone)
        except Exception as error:  # a declared check that cannot even look at the stub
            failures = [f'{run.describe()} the declared checks raised: {error!r}']
        check(f'SC-1 {run.describe()} is red under a do-nothing writer', bool(failures),
              'the row passed a writer that printed and wrote nothing')
        if failures:
            print(f'    SC-1 {run.describe()}: red on {failures[0].split(" (")[0]}')


def comparator_controls(run: RowRun) -> None:
    """SC-2: a flipped byte, a flipped mode and an added file each redden a green row.

    The mutations are made to the files a green row published, in its own checkout, and
    the observation is taken again with the same walker the row used: this is the
    comparator's sensitivity, not a bookkeeping test.
    """
    green = compare(run)
    check('SC-2 the control row is green before it is mutated', not green, str(green[:2]))
    relative = f'{DATA}/go.sum'
    published = run.go.root / relative
    check('SC-2 the control row published the file it mutates', published.is_file())

    def observed():
        clone = Run('go', root=run.go.root, tmpdir=run.go.tmpdir, status=run.go.status,
                    stdout=run.go.stdout, stderr=run.go.stderr,
                    tree_before=run.go.tree_before,
                    tree_after=wt.entries(run.go.root), tmp_before=run.go.tmp_before,
                    tmp_after=run.go.tmp_after, requests=run.go.requests,
                    extra=run.go.extra)
        clone.proxy_url = run.go.proxy_url
        clone.supervisor_root = run.go.supervisor_root
        return RowRun(run.row, run.label, run.oracle, clone, run.reminder)

    original = published.read_bytes()
    original_mode = published.stat().st_mode & 0o777
    extra = run.go.root / DATA / 'extra.txt'
    try:
        published.write_bytes(original[:-1] + bytes([original[-1] ^ 1]))
        failures = compare(observed())
        check('SC-2 the comparator reddens on one published byte', bool(failures),
              'a flipped byte passed')
        if failures:
            print(f'    SC-2 one published byte: red on {failures[0].split(" (")[0]}')

        published.write_bytes(original)
        published.chmod(original_mode ^ 0o020)
        failures = compare(observed())
        check('SC-2 the comparator reddens on one published mode', bool(failures),
              'a flipped mode passed')
        if failures:
            print(f'    SC-2 one published mode: red on {failures[0].split(" (")[0]}')

        published.chmod(original_mode)
        extra.write_text('an extra published file\n')
        failures = compare(observed())
        check('SC-2 the comparator reddens on one added file', bool(failures),
              'an extra file passed')
        if failures:
            print(f'    SC-2 one extra file: red on {failures[0].split(" (")[0]}')
    finally:
        published.write_bytes(original)
        published.chmod(original_mode)
        if extra.exists():
            extra.unlink()
    check('SC-2 the control row is green again after the mutations are undone',
          not compare(observed()), 'the control row did not come back')


def normalizer_controls(run: RowRun) -> None:
    """SC-3: the normalizer replaces only declared fragments, and an undeclared one reddens."""
    root, tmpdir, proxy = run.oracle.root, run.oracle.tmpdir, '<the origin>'
    declared = {
        'the checkout root': (str(root), '<ROOT>'),
        'TMPDIR': (str(tmpdir), '<TMP>'),
        'the publication scratch': (f'{tmpdir}/upgrade-gopls.publish.abcdef', '<PUBWORK>'),
        'the invocation scratch': (f'{tmpdir}/upgrade-gopls.abcdef', '<WORK>'),
        'the retained proposal': (f'{tmpdir}/gopls-closure-proposal.abcdef', '<PROPOSAL>'),
    }
    for label, (text, token) in declared.items():
        check(f'SC-3 the normalizer replaces {label}', token in normalize(
            text, root=root, tmpdir=tmpdir, proxy=proxy), text)
    undeclared = '/var/tmp/undeclared/upgrade-gopls.publish-not-a-scratch'
    check('SC-3 an undeclared path fragment stays unnormalized',
          normalize(undeclared, root=root, tmpdir=tmpdir, proxy=proxy) == undeclared,
          undeclared)
    # And the row reddens when that fragment reaches its output: the fragment is appended to
    # the stream file this row wrote and read back, so the mutant is the row's own output
    # and not a string assembled here. The normalizer cannot hide a difference the
    # classifier did not declare.
    stream = run.go.extra.get('stream')
    check('SC-3 the control row saved its own output', stream is not None and
          pathlib.Path(stream).is_file(), str(stream))
    if stream is not None:
        saved = pathlib.Path(stream)
        original = saved.read_text()
        try:
            saved.write_text(original + undeclared + '\n')
            mutant = saved.read_text()
        finally:
            saved.write_text(original)
        clone = Run('go', root=run.go.root, tmpdir=run.go.tmpdir, status=run.go.status,
                    stdout=mutant, stderr=run.go.stderr,
                    tree_before=run.go.tree_before, tree_after=run.go.tree_after,
                    tmp_before=run.go.tmp_before, tmp_after=run.go.tmp_after,
                    requests=run.go.requests, extra=run.go.extra)
        clone.proxy_url = run.go.proxy_url
        clone.supervisor_root = run.go.supervisor_root
        failures = compare(RowRun(run.row, run.label, run.oracle, clone, run.reminder))
        check('SC-3 an undeclared path fragment reddens the row', bool(failures),
              'the mutant stream passed')
        if failures:
            print(f'    SC-3 the undeclared fragment: red on {failures[0].split(" (")[0]}')


def mapping_control() -> None:
    """Every declared text difference is witnessed by a line some row produced."""
    for index, (side, pattern, token) in enumerate(MAPPING):
        check(f'the mapping entry {side} {pattern.pattern!r} is witnessed by a row',
              MAPPING_USES.get(index, 0) > 0, 'no row produced this text')


# --- the supervisor and the sandboxed run -----------------------------------

def supervise(go_root: pathlib.Path, workspace: pathlib.Path) -> int:
    """Run the sandboxed suite and do the one thing it cannot: deliver a signal."""
    root = pathlib.Path(tempfile.mkdtemp(prefix='gopls-writer-parity-')).resolve()
    launcher = root / 'bin'
    wt.write_launcher(launcher)
    # Before any child exists: this is the witness a Linux second pass is judged by.
    confinement.record_supervisor(root)
    tools = wt.resolved_writer_tools(wt.writer_path(go_root, launcher),
                                     wt.ORACLE_WRITER_TOOLS + wt.WRITER_TOOLS)
    (root / wt.WRITER_TOOLS_FILE).write_text(json.dumps(tools) + '\n')
    (root / wt.UNLISTED_BINARY_FILE).write_text(
        json.dumps({'path': wt.resolve_unlisted_binary(tools)}) + '\n')
    binary = build_fixture_binary(workspace)
    environment = {key: value for key, value in os.environ.items()
                   if key not in ('FIXTURE_SANDBOXED', 'FIXTURE_EXEC_RESTRICTED')}
    child = subprocess.Popen(
        [sys.executable, str(pathlib.Path(__file__).resolve()), '--inside', '--go-root',
         str(go_root), '--root', str(root), '--work', str(workspace), '--binary',
         str(binary), *[f'--only={name}' for name in ONLY]],
        env=environment, start_new_session=True)
    try:
        while child.poll() is None:
            if (root / wt.SIGNAL_REQUEST).exists():
                verdict = wt.consume_request(root, child.pid)
                (root / wt.SIGNAL_RESULT).write_text(verdict + '\n')
            if (root / wt.PROBE_REQUEST).exists():
                # `ps` is an unregistered executable inside the boundary; the liveness one
                # R13a asks about can only be answered from out here.
                wt.answer_probe(root)
            time.sleep(0.05)
    finally:
        if child.poll() is None:
            child.kill()
        child.wait(timeout=120)
    return child.returncode


def build_fixture_binary(workspace: pathlib.Path) -> pathlib.Path:
    """The `example_fixture` writer, built outside the boundary by its own entry point."""
    result = subprocess.run(['/bin/bash', str(REPOSITORY_ROOT / 'script/build/avm-pin.sh'),
                             '--fixture'], cwd=str(REPOSITORY_ROOT), capture_output=True,
                            text=True, timeout=1800,
                            env={**os.environ, 'GOFLAGS': '-mod=vendor',
                                 'GOTOOLCHAIN': 'go1.27.3'})
    if result.returncode != 0:
        raise SystemExit('gopls-writer-parity: cannot build the fixture writer: '
                         + (result.stderr or result.stdout).strip())
    binary = pathlib.Path(result.stdout.strip())
    if not binary.is_file():
        raise SystemExit(f'gopls-writer-parity: the fixture writer is not a file: {binary}')
    return binary


def run_inside(go_root: pathlib.Path, root: pathlib.Path, workspace: pathlib.Path,
               binary: pathlib.Path) -> int:
    import sandbox  # noqa: F401 - imported only inside the boundary

    tools = json.loads((root / wt.WRITER_TOOLS_FILE).read_text())
    unlisted = json.loads((root / wt.UNLISTED_BINARY_FILE).read_text())['path']
    inventory = sorted(set(wt.full_inventory(go_root, root / 'bin', tools)) |
                       {str(binary), os.path.realpath(sys.executable)})
    proofs = []

    def prove() -> str:
        proofs.append(wt.confinement_proof(sandbox, tools, unlisted))
        return '' if proofs[-1].proven else proofs[-1].detail

    readable = [str(FIXTURES), str(REPOSITORY_ROOT), str(go_root)]
    if unlisted is not None:
        readable.append(unlisted)
    try:
        confinement.enter(
            sandbox, prove, executables=inventory,
            writable=[str(root), str(workspace), tempfile.gettempdir(), '/tmp',
                      '/private/tmp'],
            readable=readable, root=root)
    except confinement.Refusal as error:
        print(f'ISOLATION-UNAVAILABLE: {error}', file=sys.stderr)
        return 3
    proof = proofs[-1]
    check('the boundary is demonstrated from inside it, not assumed from a marker',
          proof.proven, proof.detail)
    check('a copied allowed binary cannot be executed from writable scratch',
          proof.allowed_copy == 'denied', proof.allowed_copy)
    check('a copied unlisted executable cannot be executed either',
          proof.unlisted_copy == 'denied', proof.unlisted_copy)
    import guards
    guards.install(inventory)
    return run_suite(go_root, root, workspace, binary)


def run_suite(go_root: pathlib.Path, root: pathlib.Path, workspace: pathlib.Path,
              binary: pathlib.Path) -> int:
    pin_dir = workspace / 'pin'
    wt.write_pin_directory(pin_dir, binary)
    fixture = fixture_module.build(workspace / 'fixture', go_root)
    context = Context(go_root=go_root, workspace=workspace, proxy=fixture.proxy,
                      binary=binary, supervisor_root=root, launcher=root / 'bin')
    progress(f'gopls-writer-parity: workspace {workspace}')
    try:
        oracle_identity()
        table = rows(go_root, workspace)
        selected = [row for row in table if not ONLY or row.name.lower() in ONLY]
        if ONLY and not selected:
            raise SystemExit(f'gopls-writer-parity: --only named no row of the table: '
                             f'{list(ONLY)}')
        # A row that starts from another row's result needs that row: `--only R04` runs R01
        # first rather than refusing, so development means one row plus its ancestors.
        if ONLY:
            needed = {row.name for row in selected}
            changed = True
            while changed:
                changed = False
                for row in table:
                    if row.name in needed and row.copy_from:
                        ancestor = row.copy_from.removeprefix('R')
                        if ancestor not in needed:
                            needed.add(ancestor)
                            changed = True
            selected = [row for row in table if row.name in needed]
        check('the table declares every row of the plan', len(table) == ROW_COUNT,
              f'{len(table)} declarations for {ROW_COUNT} rows')
        # The census, printed whether or not `--only` narrowed the run.
        progress(f'gopls-writer-parity: rows={len(table)} selected={len(selected)} '
                 f"families={' '.join(sorted({row.family for row in table})[:3])}...")
        progress('gopls-writer-parity: table ' + ' '.join(f'R{row.name}' for row in table))
        for index, row in enumerate(selected, start=1):
            context.execute(row, index, len(selected))
        runs = [run for label in context.runs for run in context.runs[label]]
        stub_control(runs)
        if 'R01' in context.runs:
            comparator_controls(context.runs['R01'][0])
            normalizer_controls(context.runs['R01'][0])
        else:
            progress('gopls-writer-parity: R01 did not run, so SC-2/SC-3 were not exercised')
        mapping_control()
        if not ONLY:
            labels = {run.describe() for runs in context.runs.values() for run in runs}
            check('every frozen entry is a comparison this table ran',
                  set(FROZEN_DOCUMENT) <= labels,
                  str(sorted(set(FROZEN_DOCUMENT) - labels)))
            check('every comparison has a frozen entry',
                  labels <= set(FROZEN_DOCUMENT),
                  str(sorted(labels - set(FROZEN_DOCUMENT))))
        # SC-4: the floors, printed whether or not they hold.
        progress('')
        progress(f'gopls-writer-parity: {context.rows_run} rows, {context.comparisons} '
                 f'comparisons, {context.compared_files} compared paths, '
                 f'{context.children_logged} recorded children')
        progress(f'gopls-writer-parity: floors rows>={ROW_COUNT} '
                 f'comparisons>={MINIMUM_COMPARISONS} '
                 f'paths-per-publish-row>={MINIMUM_COMPARED_FILES} '
                 f'requests>={MINIMUM_REQUESTS} children>={MINIMUM_CHILDREN}')
        check('the row count is the frozen one', context.rows_run == ROW_COUNT,
              f'{context.rows_run}, frozen {ROW_COUNT}')
        full = not ONLY
        if full:
            check('the comparison count is at or above the frozen floor',
                  context.comparisons >= MINIMUM_COMPARISONS,
                  f'{context.comparisons}, floor {MINIMUM_COMPARISONS}')
        for row in selected:
            if row.publishes:
                check(f'R{row.name} compared at least {MINIMUM_COMPARED_FILES} paths',
                      row.compared_files >= MINIMUM_COMPARED_FILES,
                      f'{row.compared_files} paths',)
            elif row.compared_files:
                progress(f'gopls-writer-parity: R{row.name} compared '
                         f'{row.compared_files} paths (a refusal row: no publish floor)')
        if full:
            check('the children log has at least the frozen floor',
                  context.children_logged >= MINIMUM_CHILDREN,
                  f'{context.children_logged} children')
    finally:
        fixture.proxy.close()
        # A development run can keep the work dir: the row's own files are the evidence
        # for the next fix, and `--only` keeps the tree small enough to read.
        if os.environ.get('GOPLS_WRITER_PARITY_KEEP'):
            progress(f'gopls-writer-parity: kept the workspace at {workspace}')
        else:
            scratch_module.remove_tree(workspace)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--go-root', required=True,
                        help='the selected Go root (absolute) the fixture children use')
    parser.add_argument('--inside', action='store_true', help='internal: run the suite')
    parser.add_argument('--root', help='internal: the supervisor scratch root')
    parser.add_argument('--work', help='internal: the workspace to reuse')
    parser.add_argument('--binary', help='internal: the fixture writer to drive')
    parser.add_argument('--only', action='append', default=[], metavar='ROW',
                        help='run only the named row (R01 or 01), for development; '
                             'the full run is the only gate')
    arguments = parser.parse_args()
    global ONLY, FROZEN_DOCUMENT
    # Printed once, by the one process that is not itself re-executed into the boundary;
    # the freeze line is the first line of the run, not a line per entry.
    if arguments.inside:
        FROZEN_DOCUMENT = load_frozen(FROZEN)
    else:
        print(FROZEN_SUMMARY)
    # `--only R13a`, `r13a` and `13a` all name the row the table calls `13a`.
    ONLY = tuple(name.strip()[1:] if name.strip()[:1] in ('R', 'r') else name.strip()
                 for name in arguments.only)
    ONLY = tuple(name.lower() for name in ONLY)
    go_root = pathlib.Path(arguments.go_root)
    if not go_root.is_absolute() or not (go_root / 'bin' / 'go').is_file():
        print(f'gopls-writer-parity: --go-root must be an absolute Go root: {go_root}',
              file=sys.stderr)
        return 2
    if not arguments.inside:
        workspace = pathlib.Path(tempfile.mkdtemp(prefix='gopls-writer-parity-work-'))
        try:
            return supervise(go_root, workspace)
        finally:
            if os.environ.get('GOPLS_WRITER_PARITY_KEEP'):
                progress(f'gopls-writer-parity: kept the workspace at {workspace}')
            else:
                scratch_module.remove_tree(workspace)
    root = pathlib.Path(arguments.root).resolve()
    workspace = pathlib.Path(arguments.work).resolve()
    binary = pathlib.Path(arguments.binary).resolve()
    if not (root / 'bin').is_dir():
        print('gopls-writer-parity: --inside needs the supervisor scratch root',
              file=sys.stderr)
        return 2
    status = run_inside(go_root, root, workspace, binary)
    if Failures:
        print()
        for failure in Failures:
            print(f'gopls-writer-parity: {failure}', file=sys.stderr)
        print(f'gopls-writer-parity: {len(Failures)} failure(s), {Passed} check(s) passed',
              file=sys.stderr)
        return 1
    print(f'gopls-writer-parity: all {Passed} checks closed')
    return status


if __name__ == '__main__':
    sys.exit(main())
