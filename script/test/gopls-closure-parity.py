#!/usr/bin/env python3
"""One-sided claims about the gopls closure reader: the layer's own Go `check` (#249).

The second implementation is gone. #254 deleted the Python reader that preceded this
one, so every row here is a claim about one program, frozen on `VERIFIED_ON` at
`VERIFIED_AT` -- the last run in which the two were still compared. All 68 cases were
compared rows; the 7 `FIXED (#188 G3)` cases were two-sided witnesses of a defect this
reader refuses, and are now one-sided.

This file also carries the repository's deletion guard (`test_deleted_oracle_is_absent`):
the seven deleted paths, the names and digests of their bytes, the API names they
defined and the machinery that only ran them are absent from every tracked file, and
twelve reintroduction controls prove the guard is not stuck green.

Each case copies the committed five files into a fresh directory, mutates the copy,
and asserts:

  * the status (0 accepted, 1 refused),
  * the exact stdout the consumer parses (`v0.23.0`) and an empty stderr when it
    accepts, an empty stdout and a diagnostic naming the rule when it refuses,
  * and, for a refusal, the fragment of that diagnostic, so a case cannot quietly
    come to carry another rule that happens to share its verdict.

A table over nothing is a failure (ruling R-a): the case table is declared here, every
case runs, and each of the 13 families carries a floor -- its own size at the step that
set it (#254 S3), so a deleted case is a red family line, not a smaller total.

What no longer fails, and why: a rule the two readers interpreted differently on an
input outside this table (it was never covered); a Python verdict change (there is no
Python verdict); an "undeclared divergence" (that rule needed two verdicts, and every
former divergence is now an ordinary row with its own fragment).

The OS boundary is unchanged (#254 ruling G2). This suite starts no program of its own
except the helper and the `go` child that builds it, and it reads only the committed
bytes; what the boundary does and does not prove is CONTRIBUTING's paragraph, not this
suite's claim.

Paths are absolute and resolved (`Path.resolve()`), so a checkout reached through a
symlinked prefix gives the same answer (ruling R-e).
"""
from __future__ import annotations

import argparse
import base64
import dataclasses
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / 'script' / 'test' / 'fixtures'))
import deletion_guard  # noqa: E402 - after the fixture path is importable

EXAMPLE = ROOT / 'examples/layers/go-dev'
DATA = EXAMPLE / 'data/gopls-closure'
HELPER_BUILDER = ROOT / 'script/build/example-helper.sh'
PIN_FILE = 'pin.json'
ROOT_EVIDENCE_FILE = 'gopls.go.mod'
LICENSE_FILE = 'THIRD_PARTY_LICENSES'
GO_MOD_FILE = 'go.mod'
GO_SUM_FILE = 'go.sum'
ROOT_MODULE = 'golang.org/x/tools/gopls'
FILES = (GO_MOD_FILE, GO_SUM_FILE, ROOT_EVIDENCE_FILE, PIN_FILE, LICENSE_FILE)
PINNED_RELEASE = 'v0.23.0'
PINNED_GO = '1.27.3'
# The last run in which a second implementation still existed. Both constants are fixed on
# purpose: moving them would claim a comparison that can no longer happen.
VERIFIED_ON = '2026-12-10'
VERIFIED_AT = '26c0950'
FROZEN_SUMMARY = (f'frozen: claims about the Go programs, last compared with a second '
                  f'implementation on {VERIFIED_ON} ({VERIFIED_AT})')

# The families and their floors. Each floor is the count this step's own green run
# printed for that family (#254 S3, plan §6.2): a family below it, or at zero, is a
# deleted rule rather than a smaller table.
FAMILIES = {
    'committed bytes accepted': 4,
    'input set': 5,
    'pin grammar': 10,
    'file digests': 4,
    'wrapper canonical form': 6,
    'checksums': 6,
    'root evidence h1': 1,
    'adoption and language': 5,
    'module list': 2,
    'notices': 5,
    'review scope': 10,
    'caller assertions': 3,
    'fixed G3': 7,
    # The deletion guard's own rows: the twelve reintroduction controls, the control
    # that the guard is not stuck red, and one row per live table entry. Counted here
    # so a guard that stopped running is a red family line like any other.
    'deleted oracle': 70,
}
# The corpus families only: the deletion guard's family is counted from its own rows.
MINIMUM_CASES = sum(size for family, size in FAMILIES.items() if family != 'deleted oracle')
MINIMUM_ACCEPTS = 5
MINIMUM_REFUSALS = 63
MINIMUM_FAMILIES = 14

ACCEPT = 0
REFUSE = 1


@dataclasses.dataclass(frozen=True)
class Case:
    """One claim: a mutation of the committed bytes, the verdict Go must reach, and
    the fragment of the diagnostic that names the rule when it refuses."""

    name: str
    mutate: 'Callable[[pathlib.Path], None]'
    expect: int
    fragment: str = ''
    # Set from CASE_FAMILY at the end of corpus(), so a deleted case lowers its family
    # rather than leaving a table entry nobody can see.
    family: str = ''
    # The former divergence this case witnessed (#188 G3), if any: its entry carries the
    # Go verdict, the diagnostic fragment and the reason, so the case cannot restate (or
    # reverse) them.
    former: 'Former | None' = None
    args: tuple[str, ...] = ()


# --- mutation helpers -------------------------------------------------------
def read(directory: pathlib.Path, name: str) -> bytes:
    return (directory / name).read_bytes()


def write(directory: pathlib.Path, name: str, content: bytes) -> None:
    (directory / name).write_bytes(content)


def rewrite(directory: pathlib.Path, name: str, mutate) -> None:
    before = read(directory, name)
    after = mutate(before)
    assert after != before, f'{name}: the mutation did not apply'
    write(directory, name, after)


def append(directory: pathlib.Path, name: str, text: bytes) -> None:
    rewrite(directory, name, lambda raw: raw + text)


def drop_line(directory: pathlib.Path, name: str, fragment: str) -> None:
    def mutate(raw: bytes) -> bytes:
        lines = raw.split(b'\n')
        kept = [line for line in lines if fragment.encode() not in line]
        assert len(kept) == len(lines) - 1, f'{name}: no single line carries {fragment!r}'
        return b'\n'.join(kept)
    rewrite(directory, name, mutate)


def edit_pin(directory: pathlib.Path, edit) -> None:
    document = json.loads(read(directory, PIN_FILE).decode())
    edit(document)
    write(directory, PIN_FILE, (json.dumps(document, indent=2) + '\n').encode())


def repin(directory: pathlib.Path) -> None:
    """Re-bind the four file digests and the two scope digests.

    `modules[].h1`/`go_mod_h1` and the reviewer/date are deliberately untouched:
    the cases that move them are testing exactly the disagreement an automatic
    repair would hide.
    """
    digests = {name: hashlib.sha256(read(directory, name)).hexdigest()
               for name in (GO_MOD_FILE, GO_SUM_FILE, ROOT_EVIDENCE_FILE, LICENSE_FILE)}

    def edit(document):
        document['files'] = digests
        document['authentication']['scope']['go.mod'] = digests[GO_MOD_FILE]
        document['authentication']['scope']['go.sum'] = digests[GO_SUM_FILE]

    edit_pin(directory, edit)


def h1_of_go_mod(raw: bytes) -> str:
    """The go.sum go.mod h1 of a root module's bytes, as Go computes it."""
    inner = hashlib.sha256(raw).hexdigest()
    digest = hashlib.sha256(f'{inner}  go.mod\n'.encode()).digest()
    return 'h1:' + base64.b64encode(digest).decode()


def repin_root_evidence(directory: pathlib.Path) -> None:
    """Re-bind the committed root evidence to go.sum and to the pin, then re-pin.

    The cases that mutate `gopls.go.mod` must do this or the evidence h1 rule fires
    first on both sides and the rule under test is never reached.
    """
    digest = h1_of_go_mod(read(directory, ROOT_EVIDENCE_FILE))

    def mutate(raw: bytes) -> bytes:
        lines = raw.decode().split('\n')
        replaced = 0
        for index, line in enumerate(lines):
            fields = line.split(' ')
            if len(fields) == 3 and fields[0] == ROOT_MODULE and fields[1].endswith('/go.mod'):
                lines[index] = ' '.join(fields[:2] + [digest])
                replaced += 1
        assert replaced == 1, 'go.sum: no root go.mod line to re-bind'
        return '\n'.join(lines).encode()

    rewrite(directory, GO_SUM_FILE, mutate)

    def edit(document):
        for module in document['modules']:
            if module['path'] == ROOT_MODULE:
                module['go_mod_h1'] = digest

    edit_pin(directory, edit)
    repin(directory)


def notice_frames(directory: pathlib.Path) -> tuple[bytes, list[bytes]]:
    """Split the length-framed evidence into its header and whole frames."""
    raw = read(directory, LICENSE_FILE)
    marker = b'=== '
    first = raw.index(marker)
    header, rest = raw[:first], raw[first:]
    frames = []
    while rest:
        following = rest.find(marker, len(marker))
        if following < 0:
            frames.append(rest)
            break
        frames.append(rest[:following])
        rest = rest[following:]
    assert len(frames) >= 30, f'found {len(frames)} notice frames, want at least 30'
    assert header + b''.join(frames) == raw, 'the frame split does not rejoin'
    return header, frames


def write_frames(directory: pathlib.Path, header: bytes, frames: list[bytes]) -> None:
    write(directory, LICENSE_FILE, header + b''.join(frames))


def frame(path: str, version: str, name: str, body: bytes) -> bytes:
    digest = hashlib.sha256(body).hexdigest()
    return (f'=== {path} {version} {name} bytes={len(body)} sha256={digest}\n'
            .encode() + body + b'\n')


def second_version(directory: pathlib.Path, path: str, version: str, other: str) -> None:
    """Add a second version of one module path, coherently.

    Its frames, its go.sum lines and its pin row all match, and the row is inserted
    *before* the real one, so the only thing that can decide the case is that one
    path appears at two versions.
    """
    header, frames = notice_frames(directory)
    selected = [candidate for candidate in frames
                if candidate.startswith(f'=== {path} {version} '.encode())]
    assert len(selected) == 1, f'no single frame for {path}@{version}'
    moved = selected[0].replace(f'=== {path} {version} '.encode(),
                                f'=== {path} {other} '.encode(), 1)
    write_frames(directory, header, frames + [moved])

    readings = {}

    def add_row(document):
        for index, module in enumerate(document['modules']):
            if module['path'] == path and module['version'] == version:
                readings['h1'] = module['h1']
                readings['go_mod_h1'] = module['go_mod_h1']
                duplicate = dict(module)
                duplicate['version'] = other
                # Immediately before the real row, so the path order the Python
                # reader also checks is untouched and the only rule in question is
                # the one-version-per-path rule.
                document['modules'].insert(index, duplicate)
                return
        raise AssertionError(f'the pin does not select {path}@{version}')

    edit_pin(directory, add_row)

    def add_sum(raw: bytes) -> bytes:
        lines = raw.decode().split('\n')
        inserted = False
        kept = []
        for line in lines:
            if not inserted and line.startswith(f'{path} {version} '):
                kept.append(f'{path} {other} {readings["h1"]}')
                kept.append(f'{path} {other}/go.mod {readings["go_mod_h1"]}')
                inserted = True
            kept.append(line)
        assert inserted, f'go.sum: no lines for {path} {version}'
        return '\n'.join(kept).encode()

    rewrite(directory, GO_SUM_FILE, add_sum)


def replace_digest_character(directory: pathlib.Path, prefix: str) -> None:
    def mutate(raw: bytes) -> bytes:
        for line in raw.decode().split('\n'):
            if not line.startswith(prefix):
                continue
            digest = line[len(prefix):]
            replacement = 'B' if digest.startswith('A') else 'A'
            return raw.replace(line.encode(), (prefix + replacement + digest[1:]).encode(), 1)
        raise AssertionError(f'no line named by {prefix!r}')

    rewrite(directory, GO_SUM_FILE, mutate)


# --- the corpus -------------------------------------------------------------
def corpus() -> list[Case]:
    cases: list[Case] = []
    add = cases.append

    # Accepted: the positive control, and the Dockerfile's two assertions.
    add(Case('committed data', lambda directory: None, ACCEPT))
    add(Case('committed data with the recipe assertions', lambda directory: None, ACCEPT, args=('--expect-gopls', PINNED_RELEASE, '--expect-go', PINNED_GO)))
    add(Case('committed data with the release assertion alone', lambda directory: None,
             ACCEPT, args=('--expect-gopls', PINNED_RELEASE)))
    add(Case('committed data with the compiler assertion alone', lambda directory: None,
             ACCEPT, args=('--expect-go', PINNED_GO)))

    # The input set: five regular files, nothing else.
    add(Case('a missing input', lambda directory: (directory / GO_SUM_FILE).unlink(),
             REFUSE, 'missing input: go.sum'))
    add(Case('an unreviewed extra input',
             lambda directory: write(directory, '.extra', b'unexpected'), REFUSE,
             'unreviewed input: .extra'))
    add(Case('a missing input beside an unreviewed one',
             lambda directory: ((directory / GO_SUM_FILE).unlink(),
                                write(directory, '.extra', b'unexpected')),
             REFUSE, 'missing input: go.sum'))
    add(Case('a symlinked input', symlink_input, REFUSE, 'symlink go.sum'))
    add(Case('a directory where an input belongs', directory_input, REFUSE,
             'not a regular file: pin.json'))

    # The pin document's grammar.
    add(Case('an unknown pin key',
             lambda directory: edit_pin(directory,
                                        lambda document: document.update(extra=True)),
             REFUSE, "pin.json: unknown key 'extra'"))
    add(Case('a missing pin key',
             lambda directory: edit_pin(directory,
                                        lambda document: document.pop('gopls')),
             REFUSE, "pin.json: missing 'gopls'"))
    add(Case('schema written as a float',
             lambda directory: rewrite(directory, PIN_FILE,
                                       lambda raw: raw.replace(b'"schema": 1',
                                                               b'"schema": 1.0', 1)),
             REFUSE, 'schema: expected an integer'))
    add(Case('schema written as a boolean',
             lambda directory: rewrite(directory, PIN_FILE,
                                       lambda raw: raw.replace(b'"schema": 1',
                                                               b'"schema": true', 1)),
             REFUSE, 'schema: expected an integer'))
    add(Case('a duplicate pin key',
             lambda directory: rewrite(directory, PIN_FILE,
                                       lambda raw: raw.replace(
                                           b'"gopls": "v0.23.0"',
                                           b'"gopls": "v0.23.0", "gopls": "v0.23.0"', 1)),
             REFUSE, "duplicate key 'gopls'"))
    add(Case('a leading byte-order mark',
             lambda directory: rewrite(directory, PIN_FILE,
                                       lambda raw: b'\xef\xbb\xbf' + raw),
             REFUSE, 'leading UTF-8 BOM is not accepted'))
    add(Case('a NaN constant',
             lambda directory: rewrite(directory, PIN_FILE,
                                       lambda raw: raw.replace(b'"schema": 1',
                                                               b'"schema": NaN', 1)),
             REFUSE, 'not valid JSON'))
    add(Case('the wrong wrapper module',
             lambda directory: edit_pin(directory, lambda document: document.update(
                 module='agent-vm.invalid/other')),
             REFUSE, 'module must be agent-vm.invalid/go-dev/gopls-closure'))
    add(Case('a release that is not an exact version',
             lambda directory: edit_pin(directory, lambda document: document.update(
                 gopls='v0.23')),
             REFUSE, 'gopls: expected an exact vX.Y.Z release version'))
    add(Case('an unsupported schema',
             lambda directory: edit_pin(directory, lambda document: document.update(
                 schema=2)),
             REFUSE, 'pin.json: unsupported schema'))

    # The four digests the pin carries.
    for name in (GO_MOD_FILE, GO_SUM_FILE, ROOT_EVIDENCE_FILE, LICENSE_FILE):
        add(Case(f'changed bytes in {name}',
                 lambda directory, name=name: append(directory, name, b'\n'),
                 REFUSE, f'{name}: bytes differ from the committed digest'))

    # The wrapper's canonical form.
    add(Case('a replace directive in the wrapper', wrapper_replace, REFUSE,
             'directive not allowed: replace'))
    add(Case('a toolchain directive in the wrapper', wrapper_toolchain, REFUSE,
             'directive not allowed: toolchain'))
    add(Case('an unfinished require block in the wrapper', wrapper_unfinished, REFUSE, 'go.mod is not in the reviewed canonical form'))
    add(Case('a wrapper module directive that is not the wrapper', wrapper_module, REFUSE, 'go.mod: module directive must be'))
    add(Case('a wrapper tool that is not gopls', wrapper_tool, REFUSE,
             'go.mod: tool directive must be exactly ' + ROOT_MODULE))
    add(Case('a require block out of sorted order', wrapper_unsorted, REFUSE,
             'go.mod is not in the reviewed canonical form'))

    # Both checksum kinds per selected module, and Go's line order.
    add(Case('the root zip h1 removed',
             lambda directory: (drop_line(directory, GO_SUM_FILE,
                                          f'{ROOT_MODULE} {PINNED_RELEASE} h1:'),
                                repin(directory)),
             REFUSE, f'go.sum lacks h1 for {ROOT_MODULE}@{PINNED_RELEASE}'))
    add(Case('the root go.mod h1 removed',
             lambda directory: (drop_line(directory, GO_SUM_FILE,
                                          f'{ROOT_MODULE} {PINNED_RELEASE}/go.mod h1:'),
                                repin(directory)),
             REFUSE, f'go.sum lacks go.mod hash for {ROOT_MODULE}@{PINNED_RELEASE}'))
    add(Case('a module go.mod h1 moved', lambda directory: (
        replace_digest_character(directory, 'github.com/fatih/camelcase v1.0.0/go.mod h1:'),
        repin(directory)), REFUSE, 'go.mod h1 differs from go.sum'))
    add(Case('a conflicting duplicate sum', lambda directory: (
        append(directory, GO_SUM_FILE,
               b'github.com/fatih/camelcase v1.0.0 '
               b'h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n'), repin(directory)),
             REFUSE, 'conflicting'))
    add(Case('two sums out of semver order', lambda directory: (
        swap_adjacent_sums(directory), repin(directory)),
             REFUSE, 'unsorted or duplicated entries'))
    add(Case('a malformed sum line', lambda directory: (
        append(directory, GO_SUM_FILE, b'mvdan.cc/gofumpt v0.10.0\n'), repin(directory)),
             REFUSE, 'malformed line'))

    # The independent root evidence h1.
    add(Case('root evidence bytes moved after its digest', root_evidence_desync, REFUSE, 'root go.mod evidence does not match go.sum'))

    # Adoption at matching root versions, and the compiler/language relation.
    add(Case('a selected version the root does not require', adoption_version, REFUSE, "differs from the root module's requirement"))
    add(Case('a selected module the root does not name', adoption_absent, REFUSE,
             'is not required by the root module'))
    # The verdict-level adoption witness: the *root's own evidence* loses a real
    # requirement and every digest is re-bound, so only the adoption rule can refuse
    # these bytes. Deleting that rule accepts them (Go 0 / Python 1).
    add(Case('a root requirement removed from the evidence', adoption_removed, REFUSE, 'is not required by the root module'))
    add(Case('a wrapper go directive that disagrees', wrapper_go_mismatch, REFUSE,
             'does not equal the root module'))
    add(Case('a language newer than the compiler', language_too_new, REFUSE,
             'is newer than the pinned compiler'))

    # The module list and the notice evidence.
    add(Case('modules out of path order', modules_unsorted, REFUSE,
             'pin.json: modules must be sorted by path'))
    add(Case('the same module row twice', modules_duplicate_row, REFUSE,
             'pin.json: duplicate module'))
    add(Case('a notice body that breaks its frame digest', notice_body_drift, REFUSE, 'license evidence differs from the committed digest'))
    add(Case('an unreviewed nested notice layout', notice_nested_layout, REFUSE,
             'unsupported license layout'))
    add(Case('a notice header naming another release', notice_header, REFUSE,
             'header disagrees with the pinned release'))
    add(Case('a truncated final notice frame', notice_truncated, REFUSE,
             'section is not newline-terminated'))
    # The regression for a 20-digit frame count: it used to overflow the length
    # arithmetic and panic (status 2) where the Python reader refuses.
    add(Case('a frame count larger than the file', notice_count_overflow, REFUSE,
             'truncated section for '))

    # The dated, scoped review.
    for name, mutate, fragment in [
        ('a scope naming another root', scope_root, 'scope root'),
        ('a scope that does not cover the committed sums', scope_sums,
         'digests differ from the committed files'),
        ('a date that is not a calendar day', review_date,
         'not a calendar date: 2026-02-30'),
        ('an unsupported determination', determination, 'unsupported determination'),
        ('a sumdb that is not the reviewed key', sumdb,
         'sumdb is not the reviewed verifier key'),
        ('empty evidence', empty_evidence, 'evidence must be recorded'),
        ('a signature claimed as verified', signature_verified,
         'does not verify VCS signatures'),
        ('a signature row that outlived its version', signature_version, 'but the closure selects'),
        ('an origin that is not this release', provenance_source,
         'not the canonical proxy .info origin'),
        ('an authenticated provenance claim', provenance_authenticated,
         'unauthenticated metadata'),
    ]:
        add(Case(name, lambda directory, mutate=mutate: mutate(directory), REFUSE,
                 fragment))

    # The caller's assertions.
    add(Case('a wrong gopls assertion', lambda directory: None, REFUSE,
             f'asserted gopls version v0.24.0 != pinned {PINNED_RELEASE}',
             args=('--expect-gopls', 'v0.24.0')))
    add(Case('a wrong Go assertion', lambda directory: None, REFUSE,
             f'pin generated with go{PINNED_GO}; the layer installs go1.27.4',
             args=('--expect-go', '1.27.4')))
    add(Case('a malformed gopls assertion', lambda directory: None, REFUSE,
             '--expect-gopls: expected an exact vX.Y.Z release version',
             args=('--expect-gopls', 'v0.23')))

    # The former divergences: #188 G3, reproduced and fixed here. Their verdict and
    # the rule their diagnostic must name come from FORMER_DIVERGENCES by name, so a
    # swapped direction is a mismatch with the register rather than an edited
    # expectation.
    add(fixed('FIXED (#188 G3): root evidence names another module', root_evidence_module))
    add(fixed('FIXED (#188 G3): root evidence has an unfinished require block',
                root_evidence_unfinished))
    add(fixed('FIXED (#188 G3): root evidence carries a tab-separated require directive',
                root_evidence_tab))
    add(fixed('FIXED (#188 G3): a duplicated framed notice', notice_duplicate_frame))
    add(fixed('FIXED (#188 G3): a duplicate notice name in one module', notice_duplicate_name))
    add(fixed('FIXED (#188 G3): two versions of one module path', module_two_versions))
    add(fixed('FIXED (#188 G3): an explicitly empty gopls assertion', lambda directory: None,
              args=('--expect-gopls', '')))
    unfamilied = [case.name for case in cases if case.name not in CASE_FAMILY]
    if unfamilied:
        raise SystemExit(f'gopls-closure-parity: {sorted(unfamilied)} belong to no family')
    return [dataclasses.replace(case, family=CASE_FAMILY[case.name]) for case in cases]


# The former divergences, registered by case name. This dictionary is the authority,
# not a set derived from whichever cases survive in `corpus()`, and each entry carries
# the Go verdict and the fragment of the Go diagnostic, so a swapped direction or a
# swapped mutant is a data mismatch rather than a paragraph that still reads correctly.
# The entry is what `fixed()` hands the case, so a former divergence cannot state its
# own verdict. The register and the corpus are held to each other by name in both
# directions in main(), which also means a deleted witness reddens there before its
# family floor can.
#
# Each reason records the Python verdict *as of `VERIFIED_ON`*: the last run in which
# the second implementation still existed, which is also the last time the sentence
# could be checked. It is history, not a live claim.
@dataclasses.dataclass(frozen=True)
class Former:
    go: int
    # The fragment the Go diagnostic must name when it refuses, and None when it
    # accepts (an accepting run writes no diagnostic, which is asserted separately).
    # Registering the fragment is what binds the *mutant*: a case whose name promises
    # one rule cannot quietly carry another rule that happens to share the verdict.
    go_fragment: 'str | None'
    python: int
    reason: str


FORMER_DIVERGENCES = {
    'FIXED (#188 G3): root evidence names another module': Former(
        REFUSE,
        'the module directive must be ' + ROOT_MODULE, ACCEPT,
        'the Python evidence reader never reads the module directive, so a wrong one '
        'passed (Python accepted, 2026-12-10); this reader refuses it (#188 G3)'),
    'FIXED (#188 G3): root evidence has an unfinished require block': Former(
        REFUSE,
        'unterminated require block', ACCEPT,
        'the Python evidence reader never checks that a require block was closed '
        '(Python accepted, 2026-12-10); this reader refuses it (#188 G3)'),
    'FIXED (#188 G3): root evidence carries a tab-separated require directive': Former(
        ACCEPT,
        None, REFUSE,
        'the Python evidence reader split the directive on one space, so a '
        'tab-separated require directive was invisible and its module was then '
        'refused as unadopted (Python refused, 2026-12-10); this reader reads it as '
        'Go does (#188 G3)'),
    'FIXED (#188 G3): a duplicated framed notice': Former(
        REFUSE,
        'duplicate notice section for ', ACCEPT,
        'the Python loader indexed framed notices by identity, so a duplicate frame '
        'collapsed and the notice set still balanced (Python accepted, 2026-12-10); '
        'this reader refuses the duplicate (#188 G3)'),
    'FIXED (#188 G3): a duplicate notice name in one module': Former(
        REFUSE,
        'pin.json: duplicate notice ', ACCEPT,
        "the Python loader keyed a module's notice rows by name, so a repeated row "
        'collapsed (Python accepted, 2026-12-10); this reader refuses it (#188 G3)'),
    'FIXED (#188 G3): two versions of one module path': Former(
        REFUSE,
        'is selected at both', ACCEPT,
        'the Python loader keyed the selection by module path, so a second version '
        'of one path vanished before the version comparisons (Python accepted, '
        '2026-12-10); this reader refuses it (#188 G3)'),
    'FIXED (#188 G3): an explicitly empty gopls assertion': Former(
        REFUSE,
        '--expect-gopls: expected an exact vX.Y.Z release version', ACCEPT,
        'argparse defaulted --expect-gopls to None and the Python reader tested '
        'truthiness, so an explicitly empty value meant "unset" (Python accepted, '
        '2026-12-10); the Go flag is a pointer, so an empty assertion fails closed'),
}


def fixed(name: str, mutate: 'Callable[[pathlib.Path], None]',
          args: tuple[str, ...] = ()) -> Case:
    """One former divergence: its verdict and fragment come from the register."""
    if name not in FORMER_DIVERGENCES:
        raise SystemExit(f'{name}: former divergence without a registered entry')
    entry = FORMER_DIVERGENCES[name]
    return Case(name=name, mutate=mutate, expect=entry.go, former=entry, args=args)


def scope_root(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['scope']['root'] = f'{ROOT_MODULE}@v0.22.0'

    edit_pin(directory, edit)
    repin(directory)


def scope_sums(directory: pathlib.Path) -> None:
    """The scope digest *is* the mutation, so this one does not re-pin: a re-pin
    would restore the value under test."""
    def edit(document):
        document['authentication']['scope']['go.sum'] = '0' * 64

    edit_pin(directory, edit)


def review_date(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['reviewed_on'] = '2026-02-30'

    edit_pin(directory, edit)
    repin(directory)


def determination(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['determination'] = 'trust-me-v1'

    edit_pin(directory, edit)
    repin(directory)


def sumdb(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['sumdb'] = 'sum.golang.org'

    edit_pin(directory, edit)
    repin(directory)


def empty_evidence(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['evidence'] = []

    edit_pin(directory, edit)
    repin(directory)


def signature_verified(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['known_vcs_signatures'][0]['verified'] = True

    edit_pin(directory, edit)
    repin(directory)


def signature_version(directory: pathlib.Path) -> None:
    def edit(document):
        document['authentication']['known_vcs_signatures'][0]['version'] = 'v1.7.0'

    edit_pin(directory, edit)
    repin(directory)


def provenance_source(directory: pathlib.Path) -> None:
    def edit(document):
        document['provenance']['source'] = (
            f'https://proxy.golang.org/{ROOT_MODULE}/@v/v0.22.0.info')

    edit_pin(directory, edit)
    repin(directory)


def provenance_authenticated(directory: pathlib.Path) -> None:
    def edit(document):
        document['provenance']['authenticated'] = True

    edit_pin(directory, edit)
    repin(directory)


def symlink_input(directory: pathlib.Path) -> None:
    path = directory / GO_SUM_FILE
    path.unlink()
    path.symlink_to(GO_MOD_FILE)


def directory_input(directory: pathlib.Path) -> None:
    path = directory / PIN_FILE
    path.unlink()
    path.mkdir()


def wrapper_replace(directory: pathlib.Path) -> None:
    append(directory, GO_MOD_FILE,
           b'\nreplace github.com/fatih/camelcase => github.com/fatih/camelcase v1.0.0\n')
    repin(directory)


def wrapper_toolchain(directory: pathlib.Path) -> None:
    append(directory, GO_MOD_FILE, b'\ntoolchain go1.99.0\n')
    repin(directory)


def wrapper_unfinished(directory: pathlib.Path) -> None:
    def mutate(raw: bytes) -> bytes:
        text = raw.decode()
        index = text.rindex(')')
        return (text[:index] + text[index + 1:]).encode()

    rewrite(directory, GO_MOD_FILE, mutate)
    repin(directory)


def wrapper_module(directory: pathlib.Path) -> None:
    rewrite(directory, GO_MOD_FILE,
            lambda raw: raw.replace(b'module agent-vm.invalid/go-dev/gopls-closure',
                                    b'module agent-vm.invalid/other', 1))
    repin(directory)


def wrapper_tool(directory: pathlib.Path) -> None:
    rewrite(directory, GO_MOD_FILE,
            lambda raw: raw.replace(f'tool {ROOT_MODULE}'.encode(),
                                    f'tool {ROOT_MODULE}d'.encode(), 1))
    repin(directory)


def wrapper_unsorted(directory: pathlib.Path) -> None:
    def mutate(raw: bytes) -> bytes:
        lines = raw.decode().split('\n')
        for index in range(len(lines) - 1):
            if lines[index].startswith('\t') and lines[index + 1].startswith('\t'):
                lines[index], lines[index + 1] = lines[index + 1], lines[index]
                return '\n'.join(lines).encode()
        raise AssertionError('no two adjacent requires to swap')

    rewrite(directory, GO_MOD_FILE, mutate)
    repin(directory)


def swap_adjacent_sums(directory: pathlib.Path) -> None:
    def mutate(raw: bytes) -> bytes:
        lines = raw.decode().split('\n')
        for index in range(len(lines) - 1):
            first, second = lines[index], lines[index + 1]
            if first.startswith('github.com/fatih/camelcase ') and second.startswith(
                    'github.com/fatih/camelcase '):
                lines[index], lines[index + 1] = second, first
                return '\n'.join(lines).encode()
        raise AssertionError('no two adjacent sums for one module to swap')

    rewrite(directory, GO_SUM_FILE, mutate)


def root_evidence_desync(directory: pathlib.Path) -> None:
    append(directory, ROOT_EVIDENCE_FILE, b'\n// re-pinned evidence only\n')
    repin(directory)


def adoption_version(directory: pathlib.Path) -> None:
    rewrite(directory, GO_MOD_FILE,
            lambda raw: raw.replace(b'\tgithub.com/fsnotify/fsnotify v1.9.0',
                                    b'\tgithub.com/fsnotify/fsnotify v1.10.0', 1))
    repin(directory)


def adoption_absent(directory: pathlib.Path) -> None:
    rewrite(directory, GO_MOD_FILE,
            lambda raw: raw.replace(b'\tgithub.com/fatih/structtag v1.2.0',
                                    b'\tgithub.com/fatih/structtagx v1.2.0', 1))
    repin(directory)


def wrapper_go_mismatch(directory: pathlib.Path) -> None:
    rewrite(directory, GO_MOD_FILE,
            lambda raw: raw.replace(b'\ngo 1.26.0\n', b'\ngo 1.26.1\n', 1))
    repin(directory)


def language_too_new(directory: pathlib.Path) -> None:
    for name in (GO_MOD_FILE, ROOT_EVIDENCE_FILE):
        rewrite(directory, name, lambda raw: raw.replace(b'\ngo 1.26.0\n',
                                                         b'\ngo 1.99.0\n', 1))
    repin_root_evidence(directory)


def modules_unsorted(directory: pathlib.Path) -> None:
    def swap(document):
        modules = document['modules']
        modules[0], modules[1] = modules[1], modules[0]

    edit_pin(directory, swap)
    repin(directory)


def modules_duplicate_row(directory: pathlib.Path) -> None:
    def duplicate(document):
        document['modules'].append(document['modules'][0])

    edit_pin(directory, duplicate)
    repin(directory)


def notice_body_drift(directory: pathlib.Path) -> None:
    def mutate(raw: bytes) -> bytes:
        header, frames = notice_frames(directory)
        end = frames[0].index(b'\n') + 1
        first = bytearray(frames[0])
        first[end] ^= 0x20
        return header + bytes(first) + b''.join(frames[1:])

    rewrite(directory, LICENSE_FILE, mutate)
    repin(directory)


def notice_nested_layout(directory: pathlib.Path) -> None:
    header, frames = notice_frames(directory)
    body = b'nested notice bytes\n'
    write_frames(directory, header, frames + [
        frame('github.com/fatih/camelcase', 'v1.0.0', 'sub/LICENSE', body)])
    digest = hashlib.sha256(body).hexdigest()

    def edit(document):
        for module in document['modules']:
            if (module['path'], module['version']) == ('github.com/fatih/camelcase',
                                                       'v1.0.0'):
                module['licenses'].append({'name': 'sub/LICENSE', 'sha256': digest})
                return
        raise AssertionError('the pin does not select the module the notice frames')

    edit_pin(directory, edit)
    repin(directory)


def notice_header(directory: pathlib.Path) -> None:
    rewrite(directory, LICENSE_FILE,
            lambda raw: raw.replace(f'for {ROOT_MODULE} v0.23.0'.encode(),
                                    f'for {ROOT_MODULE} v0.22.0'.encode(), 1))
    repin(directory)


def notice_truncated(directory: pathlib.Path) -> None:
    def mutate(raw: bytes) -> bytes:
        return raw[:-1]

    rewrite(directory, LICENSE_FILE, mutate)
    repin(directory)


def root_evidence_module(directory: pathlib.Path) -> None:
    rewrite(directory, ROOT_EVIDENCE_FILE,
            lambda raw: raw.replace(f'module {ROOT_MODULE}'.encode(),
                                    f'module {ROOT_MODULE}x'.encode(), 1))
    repin_root_evidence(directory)


def root_evidence_unfinished(directory: pathlib.Path) -> None:
    def mutate(raw: bytes) -> bytes:
        text = raw.decode()
        index = text.rindex(')')
        return (text[:index] + text[index + 1:]).encode()

    rewrite(directory, ROOT_EVIDENCE_FILE, mutate)
    repin_root_evidence(directory)


def root_evidence_tab(directory: pathlib.Path) -> None:
    """The real form: a `require` *directive* whose keyword is tab-separated from
    its operands, which is legal go.mod and invisible to a one-space split."""
    def mutate(raw: bytes) -> bytes:
        text = raw.decode().replace('\tgithub.com/fsnotify/fsnotify v1.9.0\n', '', 1)
        return (text + '\nrequire\tgithub.com/fsnotify/fsnotify v1.9.0\n').encode()

    rewrite(directory, ROOT_EVIDENCE_FILE, mutate)
    repin_root_evidence(directory)


def adoption_removed(directory: pathlib.Path) -> None:
    """Remove a real requirement from the root evidence and re-bind everything.

    The wrapper still selects it, `go.sum` still carries it and the pin still lists
    it, so the adoption restriction is the only rule that can refuse these bytes.
    """
    rewrite(directory, ROOT_EVIDENCE_FILE,
            lambda raw: raw.replace(b'\tgithub.com/fatih/structtag v1.2.0 // indirect\n',
                                    b'', 1))
    repin_root_evidence(directory)


def notice_count_overflow(directory: pathlib.Path) -> None:
    """Set the first frame's byte count to a 20-digit number, coherently."""
    def mutate(raw: bytes) -> bytes:
        start = raw.index(b'bytes=') + len(b'bytes=')
        end = start
        while raw[end:end + 1].isdigit():
            end += 1
        return raw[:start] + b'18446744073709551615' + raw[end:]

    rewrite(directory, LICENSE_FILE, mutate)
    repin(directory)


def notice_duplicate_frame(directory: pathlib.Path) -> None:
    header, frames = notice_frames(directory)
    write_frames(directory, header, frames + [frames[0]])
    repin(directory)


def notice_duplicate_name(directory: pathlib.Path) -> None:
    def duplicate(document):
        for module in document['modules']:
            if module['path'] == 'github.com/fatih/camelcase':
                module['licenses'].append(module['licenses'][0])
                return
        raise AssertionError('the pin does not select the camelcase module')

    edit_pin(directory, duplicate)
    repin(directory)


def module_two_versions(directory: pathlib.Path) -> None:
    second_version(directory, 'github.com/fatih/camelcase', 'v1.0.0', 'v0.0.1')
    repin(directory)


# --- running the reader -------------------------------------------------
def build_helper() -> pathlib.Path:
    """Build the layer's own reader for this host, with the stage's flags.

    The builder is the one place the host flags are written down, and it prints the
    absolute path of the binary it wrote. A build that fails or prints a path that
    does not exist is an error: this suite has no second way to get a reader.
    """
    os_name = 'linux' if sys.platform.startswith('linux') else 'darwin'
    result = subprocess.run(
        ['bash', str(HELPER_BUILDER), 'go-dev', '--root', str(ROOT), '--os', os_name],
        capture_output=True, text=True, check=False, cwd=ROOT)
    if result.returncode != 0:
        raise SystemExit(f'gopls-closure-parity: cannot build the host helper:\n'
                         f'{result.stdout}{result.stderr}')
    binary = pathlib.Path(result.stdout.strip().splitlines()[-1])
    if not binary.is_absolute():
        raise SystemExit(f'gopls-closure-parity: the builder printed a relative path: {binary}')
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise SystemExit(f'gopls-closure-parity: the builder printed a path with no '
                         f'executable: {binary}')
    return binary


@dataclasses.dataclass(frozen=True)
class Observation:
    status: int
    stdout: str
    stderr: str


def run(program: list[str], data: pathlib.Path, args: tuple[str, ...]) -> Observation:
    environment = dict(os.environ)
    environment['PYTHONDONTWRITEBYTECODE'] = '1'
    result = subprocess.run(program + ['check', str(data), *args], capture_output=True,
                            text=True, check=False, cwd=ROOT, env=environment)
    return Observation(result.returncode, result.stdout, result.stderr)


def failures_for(case: Case, observed: Observation) -> list[str]:
    """Every way this run disagrees with what the case declared."""
    problems: list[str] = []
    if observed.status != case.expect:
        problems.append(f'go status {observed.status}, want {case.expect} '
                        f'({observed.stderr.strip()})')
    if case.expect == ACCEPT:
        if observed.stdout != f'{PINNED_RELEASE}\n':
            problems.append(f'go accepted with stdout {observed.stdout!r}, want the '
                            f'selected release {PINNED_RELEASE!r}')
        if observed.stderr != '':
            problems.append(f'go accepted but wrote stderr {observed.stderr!r}')
    else:
        if observed.stdout != '':
            problems.append(f'go refused but wrote stdout {observed.stdout!r}')
        fragment = (case.former.go_fragment if case.former is not None
                    else case.fragment) or ''
        if fragment and fragment not in observed.stderr:
            problems.append(f'go refusal {observed.stderr.strip()!r} does not name '
                            f'{fragment!r}')
    return problems


def check_wrong_expectation_control(helper: pathlib.Path, scratch: pathlib.Path) -> str:
    """The comparator must be able to report a wrong verdict.

    This control runs one case whose expected verdict contradicts the reader and
    requires the comparator to report it. It proves the comparison can fail; it does
    **not** prove the runner is the program it claims to be. What catches a runner
    substitution is the table itself: every case asserts the status and the diagnostic
    fragment, and a table that ran another binary would fail the first case whose
    fragment it does not print.
    """
    directory = scratch / 'control'
    shutil.copytree(DATA, directory)
    observed = run([str(helper)], directory, ())
    wrong = Case('control', lambda path: None, REFUSE)
    if not failures_for(wrong, observed):
        raise SystemExit('gopls-closure-parity: the comparator accepted a case whose '
                         'expectation contradicts the reader; it cannot fail, so it '
                         'cannot pass')
    return ('control: a wrong expected verdict is reported (the table, not this '
            'control, is what catches a runner substitution)')


# Which family each case belongs to, by the name the case and the plan use. One list of
# rules, so a case that moves out of its family is a table edit rather than a comment.
CASE_FAMILY = {
    'committed data': 'committed bytes accepted',
    'committed data with the recipe assertions': 'committed bytes accepted',
    'committed data with the release assertion alone': 'committed bytes accepted',
    'committed data with the compiler assertion alone': 'committed bytes accepted',
    'a missing input': 'input set',
    'an unreviewed extra input': 'input set',
    'a missing input beside an unreviewed one': 'input set',
    'a symlinked input': 'input set',
    'a directory where an input belongs': 'input set',
    'an unknown pin key': 'pin grammar',
    'a missing pin key': 'pin grammar',
    'schema written as a float': 'pin grammar',
    'schema written as a boolean': 'pin grammar',
    'a duplicate pin key': 'pin grammar',
    'a leading byte-order mark': 'pin grammar',
    'a NaN constant': 'pin grammar',
    'the wrong wrapper module': 'pin grammar',
    'a release that is not an exact version': 'pin grammar',
    'an unsupported schema': 'pin grammar',
    f'changed bytes in {GO_MOD_FILE}': 'file digests',
    f'changed bytes in {GO_SUM_FILE}': 'file digests',
    f'changed bytes in {ROOT_EVIDENCE_FILE}': 'file digests',
    f'changed bytes in {LICENSE_FILE}': 'file digests',
    'a replace directive in the wrapper': 'wrapper canonical form',
    'a toolchain directive in the wrapper': 'wrapper canonical form',
    'an unfinished require block in the wrapper': 'wrapper canonical form',
    'a wrapper module directive that is not the wrapper': 'wrapper canonical form',
    'a wrapper tool that is not gopls': 'wrapper canonical form',
    'a require block out of sorted order': 'wrapper canonical form',
    'the root zip h1 removed': 'checksums',
    'the root go.mod h1 removed': 'checksums',
    'a module go.mod h1 moved': 'checksums',
    'a conflicting duplicate sum': 'checksums',
    'two sums out of semver order': 'checksums',
    'a malformed sum line': 'checksums',
    'root evidence bytes moved after its digest': 'root evidence h1',
    'a selected version the root does not require': 'adoption and language',
    'a selected module the root does not name': 'adoption and language',
    'a root requirement removed from the evidence': 'adoption and language',
    'a wrapper go directive that disagrees': 'adoption and language',
    'a language newer than the compiler': 'adoption and language',
    'modules out of path order': 'module list',
    'the same module row twice': 'module list',
    'a notice body that breaks its frame digest': 'notices',
    'an unreviewed nested notice layout': 'notices',
    'a notice header naming another release': 'notices',
    'a truncated final notice frame': 'notices',
    'a frame count larger than the file': 'notices',
    'a scope naming another root': 'review scope',
    'a scope that does not cover the committed sums': 'review scope',
    'a date that is not a calendar day': 'review scope',
    'an unsupported determination': 'review scope',
    'a sumdb that is not the reviewed key': 'review scope',
    'empty evidence': 'review scope',
    'a signature claimed as verified': 'review scope',
    'a signature row that outlived its version': 'review scope',
    'an origin that is not this release': 'review scope',
    'an authenticated provenance claim': 'review scope',
    'a wrong gopls assertion': 'caller assertions',
    'a wrong Go assertion': 'caller assertions',
    'a malformed gopls assertion': 'caller assertions',
    'FIXED (#188 G3): root evidence names another module': 'fixed G3',
    'FIXED (#188 G3): root evidence has an unfinished require block': 'fixed G3',
    'FIXED (#188 G3): root evidence carries a tab-separated require directive':
        'fixed G3',
    'FIXED (#188 G3): a duplicated framed notice': 'fixed G3',
    'FIXED (#188 G3): a duplicate notice name in one module': 'fixed G3',
    'FIXED (#188 G3): two versions of one module path': 'fixed G3',
    'FIXED (#188 G3): an explicitly empty gopls assertion': 'fixed G3',
}


# --- the deleted oracle -------------------------------------------------------
# The prohibition table is the only exempt region: everything outside it is scanned
# like any other file, including this file's own prose. #254 deleted the Python
# reader, its stager, the frozen shell writer with its two modules and the test
# launcher, and retired the Python audit hook; these are their names, bytes and the
# machinery that only ran them.
DELETED_FILES = (
    'examples/layers/go-dev/gopls_closure.py',
    'script/dev/gopls-closure-update.py',
    'script/test/fixtures/gopls-closure/oracle',
    'script/test/fixtures/gopls-closure/oracle/gopls_closure.py',
    'script/test/fixtures/gopls-closure/oracle/gopls-closure-update.py',
    'script/test/fixtures/gopls-closure/oracle/upgrade-gopls.sh',
    'script/test/fixtures/gopls-closure/launcher.py',
    'script/test/fixtures/rust-toolchain/guards.py',
)
# Names banned in every tracked file, vendor/ and docs included. `gopls_closure`
# also covers `gopls_closure_update` and every `import gopls_closure`.
DELETED_NAMES = (
    'gopls_closure',
    'gopls-closure-update.py',
    'gopls-closure/oracle',
    'gopls-closure/launcher.py',
    'guards.py',
)
# An import does not have to spell a file name: every tracked Python file is parsed and
# its imported modules *and bound names* read, so the parenthesised form, a
# line-continued import and any alias are one rule.
DELETED_MODULES = ('gopls_closure', 'gopls_closure_update', 'guards', 'launcher')
# A renamed copy that keeps the deleted API is a reintroduction too: every tracked
# Python file's function and class definitions at any depth.
DELETED_DEFINITIONS = (
    'ClosureError', 'load_closure', 'render_go_mod', 'parse_wrapper_go_mod',
    'parse_root_go_mod', 'parse_go_sum', 'render_licenses', 'parse_licenses',
    'verify_module_build_info', 'verify_module_licenses', 'check_adoption_restriction',
    'GoEnvironment', 'StageRequest', 'MaintenanceEnvironment', 'write_candidate',
    '_carried',
)
# The five distinct sha256 values of the deleted bytes: an exact copy is the deletion
# coming back with a new name. One changed byte evades this on purpose (a copy is what
# it looks for, not a rewrite).
DELETED_DIGESTS = (
    'd90e43da9148daca2a0923157f7212bdd74c5f2d8d7037beb25e875353a2f0af',
    '06c94ed470ccb1d1e2111474e87584d6786afe12739decb8c207f9058cb34483',
    '7961aee3998622024a81b560452f31d9efd5974f3ae5eaffd0897af0da8227dd',
    '9ce364b2943719565fa8e6ff327bb48c1bfb4cf8b5e29d7899b31909c9251a29',
    '247e9ff4720c0f3c00a7ab6e9160a1679cb7038bb437fb63bd861cf13455b584',
)
# The machinery that only ran or guarded the deleted programs. Scoped, because the
# Rust guard keeps `guards.install` in its own table.
DELETED_MACHINERY = (
    'guards.install', 'oracle_sources', 'write_launcher', 'ORACLE_WRITER_TOOLS',
    'python_stage', 'PYTHON_READER', 'PYTHON_STAGER', 'bypass_checker',
    'mutant_module', 'run_install', 'recording_runner',
)
MACHINERY_SCOPE = (
    'script/test/gopls-',
    'script/test/fixtures/gopls-closure/',
    'script/test/go-example.sh',
    'script/test/example-layers.sh',
)
MACHINERY_LABEL = 'the gopls suites and fixtures'
MACHINERY_TABLE_START = '# --- the deleted oracle'
MACHINERY_TABLE_END = '\ndef test_deleted_oracle_is_absent'
# The floors of the live scan. Loose on purpose: an unrelated file deletion must not
# redden the guard, and the sentinels below carry "this is the checkout".
MINIMUM_TRACKED_FILES = 1000
MINIMUM_TRACKED_PYTHON = 100
SENTINELS = ('go.mod', 'script/test/gopls-closure-parity.py',
             'examples/layers/go-dev/Dockerfile')

DELETION_TABLE = deletion_guard.Table(
    files=DELETED_FILES,
    names=DELETED_NAMES,
    modules=DELETED_MODULES,
    definitions=DELETED_DEFINITIONS,
    digests=DELETED_DIGESTS,
    machinery=DELETED_MACHINERY,
    machinery_scope=MACHINERY_SCOPE,
    machinery_label=MACHINERY_LABEL,
    exemption=('script/test/gopls-closure-parity.py', MACHINERY_TABLE_START,
               MACHINERY_TABLE_END),
)


def tracked_bodies() -> list[tuple[str, str]]:
    """Every tracked file, decoded with replacement: the guard's whole input."""
    bodies = []
    for relative in deletion_guard.tracked(ROOT):
        try:
            body = (ROOT / relative).read_bytes().decode('utf-8', 'replace')
        except OSError:
            continue
        bodies.append((relative, body))
    return bodies


def reintroduction_controls() -> list[tuple[str, bool, str]]:
    """The guard's own controls: one plant each, plus the clean tree.

    Each control is a synthetic file set passed to the same ``scan`` the live run
    calls, so a control cannot pass on a second code path. C0 is the control that the
    guard is not stuck red; C1-C12 are the reintroductions it must catch.
    """
    base = [('README.md', '# fixture\n'), ('script/test/ok.py', 'import os\n')]
    results: list[tuple[str, bool, str]] = []

    def control(name: str, plant: 'list[tuple[str, str]]',
                rule: str, *, table: 'deletion_guard.Table' | None = None) -> None:
        findings = [str(finding) for finding in
                    deletion_guard.scan(base + plant, table or DELETION_TABLE)]
        results.append((name, any(rule in finding for finding in findings),
                        f'({findings})'))

    clean = [finding for finding in deletion_guard.scan(base, DELETION_TABLE)]
    results.append(('the clean control tree has no finding', clean == [], f'({clean})'))
    control('C1 a tracked copy of the deleted reader is reported', [
        ('examples/layers/go-dev/gopls_closure.py', 'the reader\n')],
        'examples/layers/go-dev/gopls_closure.py is absent')
    control('C2 a doc line naming the reader is reported', [
        ('docs/x.md', 'the reader `gopls_closure.py`\n')],
        "no tracked file names 'gopls_closure'")
    control('C3 an aliased import of the reader is reported', [
        ('a.py', 'import gopls_closure as model\n')],
        "no tracked Python file imports 'gopls_closure'")
    control('C4 a parenthesised from-import binds the hook name', [
        ('a.py', 'from x import (\n    guards,\n)\n')],
        "no tracked Python file imports 'guards'")
    control('C5 an aliased import of the launcher is reported', [
        ('a.py', 'import launcher as l\n')],
        "no tracked Python file imports 'launcher'")
    control('C6 a path assembled for spec_from_file_location is reported', [
        ('a.py', "importlib.util.spec_from_file_location('m', "
                 "'script/dev/gopls-closure-update.py')\n")],
        "no tracked file names 'gopls-closure-update.py'")
    control('C7 a Dockerfile mount naming the reader is reported', [
        ('Dockerfile', 'RUN --mount=type=bind,source=gopls_closure.py,target=/tmp/r.py '
                       'python3 /tmp/r.py\n')],
        "no tracked file names 'gopls_closure'")
    copied = [('script/test/fixtures/x/reader.py', 'synthetic bytes\n')]
    digest = hashlib.sha256(b'synthetic bytes\n').hexdigest()
    control('C8 a byte copy of a deleted file is reported', copied,
            'no tracked file is a byte copy of a deleted file',
            table=dataclasses.replace(DELETION_TABLE,
                                      digests=DELETED_DIGESTS + (digest,)))
    control('C9 a renamed copy that keeps the deleted API is reported', [
        ('b.py', 'def load_closure(directory):\n    ...\n')],
        "no tracked Python file defines 'load_closure'")
    owner = ROOT / 'script/test/gopls-closure-parity.py'
    planted = owner.read_text() + '# see gopls_closure\n'
    control('C10 this file is exempt only inside its table region', [
        ('script/test/gopls-closure-parity.py', planted)],
        "no tracked file names 'gopls_closure'")
    control('C11 an unparseable tracked Python file is red', [
        ('c.py', 'def broken(:\n')],
        'every tracked Python file parses, so the import scan covers it')
    control('C12 the retired hook machinery in a fixture is reported', [
        ('script/test/fixtures/gopls-closure/x.py', 'guards.install([])\n')],
        "the gopls suites and fixtures do not name 'guards.install'")
    return results


def test_deleted_oracle_is_absent() -> list[tuple[str, bool, str]]:
    """The row: the controls first, then the live scan over the whole checkout.

    Its static limits, so the claim is not wider than the check:

    * a name assembled at run time (`__import__('gopls_' + 'closure')`, a computed exec
      path) is out of reach of the text and the AST scan;
    * a reimplementation with different names and changed bytes passes: the
      definition ban covers the deleted API's names, the digest ban exact copies only;
    * a reimplementation in another language is not looked for. For the layer, the
      example-layers sweep (`unguarded example script`, exact RUN shapes) refuses a
      new script or mount; for Go code the guarded-import register and review are the
      controls, not this row;
    * only tracked files are scanned — an untracked copy is invisible, which is also
      why it cannot be productive in CI (a checkout has only tracked files);
    * content is decoded as UTF-8 with replacement, so a name inside a compressed or
      encoded blob is invisible;
    * the row runs in full `contracts.sh` (CI `contracts / fast`), not in
      `--guard-only`;
    * it proves absence of the deleted implementations, not that nothing else reaches
      the network or executes a program: that is the OS boundary's job in the suites,
      and the image's `--network=none` and RUN-shape gates in the layer.
    """
    print('deleted oracle: absent, and unnamed anywhere in the tree')
    results: list[tuple[str, bool, str]] = []
    for relative in DELETED_FILES:
        results.append((f'{relative} is absent', not (ROOT / relative).exists(), ''))
    results.extend(reintroduction_controls())

    bodies = tracked_bodies()
    findings = {finding.rule: finding for finding in
                deletion_guard.scan(bodies, DELETION_TABLE)}
    for relative in DELETED_FILES:
        rule = f'{relative} is absent'
        results.append((rule, rule not in findings, f'({findings[rule]})'
                        if rule in findings else ''))
    for name in DELETED_NAMES:
        rule = f"no tracked file names {name!r}"
        results.append((rule, rule not in findings,
                        f'({findings[rule]})' if rule in findings else ''))
    for name in DELETED_MODULES:
        rule = f"no tracked Python file imports {name!r}"
        results.append((rule, rule not in findings,
                        f'({findings[rule]})' if rule in findings else ''))
    for name in DELETED_DEFINITIONS:
        rule = f"no tracked Python file defines {name!r}"
        results.append((rule, rule not in findings,
                        f'({findings[rule]})' if rule in findings else ''))
    rule = 'no tracked file is a byte copy of a deleted file'
    results.append((rule, rule not in findings,
                    f'({findings[rule]})' if rule in findings else ''))
    rule = 'every tracked Python file parses, so the import scan covers it'
    results.append((rule, rule not in findings,
                    f'({findings[rule]})' if rule in findings else ''))
    for name in DELETED_MACHINERY:
        rule = f'{MACHINERY_LABEL} do not name {name!r}'
        results.append((rule, rule not in findings,
                        f'({findings[rule]})' if rule in findings else ''))
    python_files = [relative for relative, _body in bodies if relative.endswith('.py')]
    results.append((f'the scan covered at least {MINIMUM_TRACKED_FILES} tracked files',
                    len(bodies) >= MINIMUM_TRACKED_FILES, f'({len(bodies)})'))
    results.append((f'the scan covered at least {MINIMUM_TRACKED_PYTHON} tracked Python '
                    f'files', len(python_files) >= MINIMUM_TRACKED_PYTHON,
                    f'({len(python_files)})'))
    listing = {relative for relative, _body in bodies}
    missing = [path for path in SENTINELS if path not in listing]
    results.append(('the listing is this checkout, not an empty or foreign answer',
                    missing == [], f'({missing})'))
    for name, passed, detail in results:
        print(f'  {"ok  " if passed else "FAIL"} {name} {detail}'.rstrip())
    return results


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--keep-scratch', action='store_true',
                        help='keep the mutant trees for inspection')
    arguments = parser.parse_args(argv)
    print(FROZEN_SUMMARY)
    if not (DATA / PIN_FILE).is_file():
        raise SystemExit(f'gopls-closure-parity: missing {DATA / PIN_FILE}')
    helper = build_helper()
    scratch = pathlib.Path(tempfile.mkdtemp(prefix='gopls-closure-parity.'))
    cases = corpus()
    # The table is a declared set: a duplicated name would run one claim twice and hide
    # a missing rule.
    names = [case.name for case in cases]
    if len(set(names)) != len(names):
        raise SystemExit('gopls-closure-parity: duplicate case names')
    # The family table and the corpus are held to each other by name in both
    # directions: a case with no family cannot be counted, and a family entry with no
    # case would silently lower a floor.
    corpus_families = {case.family for case in cases} | {'deleted oracle'}
    if corpus_families != set(FAMILIES):
        raise SystemExit(f'gopls-closure-parity: the corpora use '
                         f'{sorted(corpus_families - set(FAMILIES))} and '
                         f'the floors use {sorted(set(FAMILIES) - corpus_families)}')
    # A former divergence's entry is the authority: a register entry with no case would
    # be a rule nobody witnesses, and a case with no entry could not be built at all.
    registered = set(FORMER_DIVERGENCES)
    witness = {case.name for case in cases if case.former is not None}
    if registered != witness:
        raise SystemExit(f'gopls-closure-parity: the former-divergence register and the '
                         f'cases differ: {sorted(registered ^ witness)}')
    for name, entry in FORMER_DIVERGENCES.items():
        if entry.go == REFUSE and not entry.go_fragment:
            raise SystemExit(f'{name}: the registered refusal names no fragment, so the '
                             f'rule it binds is unnamed')
        if entry.go == ACCEPT and entry.go_fragment is not None:
            raise SystemExit(f'{name}: the registered acceptance carries a fragment '
                             f'{entry.go_fragment!r}')
    try:
        control = check_wrong_expectation_control(helper, scratch)
        counts = {family: 0 for family in FAMILIES}
        guard = test_deleted_oracle_is_absent()
        counts['deleted oracle'] = len(guard)
        accepts = refusals = 0
        problems: list[str] = []
        for index, case in enumerate(cases, start=1):
            directory = scratch / f'case-{index:03d}'
            shutil.copytree(DATA, directory)
            case.mutate(directory)
            observed = run([str(helper)], directory, case.args)
            counts[case.family] += 1
            if case.expect == ACCEPT:
                accepts += 1
            else:
                refusals += 1
            found = failures_for(case, observed)
            detail = f'go={observed.status}'
            if found:
                problems.append(f'{case.name} ({detail})')
                problems.extend(f'  {problem}' for problem in found)
                print(f'case {index}/{len(cases)} FAIL {case.name} [{detail}]')
            else:
                print(f'case {index}/{len(cases)} ok   {case.name} [{detail}]')
        print(control)
        # Floors. A table over nothing is a failure, not a pass (ruling R-a), and no
        # family may *declare* floor 0: a floor that could be zero is a family that may
        # empty silently, which is the defect the floor exists to catch.
        for family, floor in FAMILIES.items():
            if floor <= 0:
                problems.append(f"family '{family}': floor {floor}, and a floor must be "
                                f"positive")
            print(f"family '{family}': {counts[family]} cases, floor {floor}")
            if counts[family] < floor or counts[family] == 0:
                problems.append(f"family '{family}': {counts[family]} cases, floor {floor}")
        if len(FAMILIES) < MINIMUM_FAMILIES:
            problems.append(f'{len(FAMILIES)} families, want at least {MINIMUM_FAMILIES}')
        if len(cases) < MINIMUM_CASES:
            problems.append(f'{len(cases)} cases, want at least {MINIMUM_CASES}')
        if accepts < MINIMUM_ACCEPTS:
            problems.append(f'{accepts} accepts, want at least {MINIMUM_ACCEPTS}: a table '
                            f'whose every case refuses proves only that it refuses')
        if refusals < MINIMUM_REFUSALS:
            problems.append(f'{refusals} refusals, want at least {MINIMUM_REFUSALS}')
        for name, passed, detail in guard:
            if not passed:
                problems.append(f'{name} {detail}')
        if problems:
            print('gopls-closure-parity: FAIL', file=sys.stderr)
            for problem in problems:
                print(problem, file=sys.stderr)
            print(f'scratch: {scratch}', file=sys.stderr)
            return 1
    finally:
        if not arguments.keep_scratch and sys.exc_info()[0] is None:
            shutil.rmtree(scratch, ignore_errors=True)
    print(f'gopls-closure-parity: {len(cases)} cases, {accepts} accepted, {refusals} '
          f'refused, all floors held')
    return 0


if __name__ == '__main__':
    sys.exit(main())
