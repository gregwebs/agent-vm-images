#!/usr/bin/env python3
"""One-sided claims about the gopls *staging* writer: `avm-pin gopls stage` (#252).

The second implementation is gone. #254 deleted the Python stager, so every case here is
a claim about one program, frozen on `VERIFIED_ON` at `VERIFIED_AT` -- the last run in
which both were still compared (`frozen-stage.json`, recorded by S1 while the comparison
was live). Per case the suite asserts the status, the normalized first refusal line, the
staged tree (relative path, sha256 and mode for every file and directory) and, for an
accepted run, the set of module objects the proxy was asked for. A case whose entry the
frozen document lacks is red, and the document and the case table are held to each other
by name in both directions.

The staged `Dockerfile` is not frozen. Its expectation is derived: the input Dockerfile's
bytes with exactly its `ARG GOPLS_VERSION=` line replaced by the case's release. The input
is the real `examples/layers/go-dev/Dockerfile`, whose comments change for reasons that
have nothing to do with staging.

Requests are measured twice and nothing more is claimed. (1) Every accepted case's module
objects are compared with the frozen set -- a set, not a list: `go mod tidy` may ask
twice and the walk order is not a contract. (2) The forbidden-path rule (`/sumdb/`,
`@latest`, a toolchain module) is decided once per case, accepted or refused, and the
decisions are counted so deleting the rule is red. Its witnesses are the synthetic control
over each forbidden shape and one live case whose `--go` names a compiler this host does
not have. No case claims live checksum-database authentication: the fixture's verifier
key is off, and the record's named origins are the production ones either way.

A frozen refusal line is the writer's own prefix followed, on the same line, by the `go`
child's diagnostic -- and that diagnostic names the platform it ran on
(`go: downloading go1.28.0 (linux/amd64)`). The platform is not a claim of this repository,
so `FROZEN_TARGET` (`<TARGET>`) replaces it: one token, one substitution, applied by the
same function that recorded the value. A frozen line that names a platform is red.

`--same-release` stages the reviewed v0.23.0 once with the shipped build and the
production proxy and compares the six committed paths byte for byte. It needs the
network, so it is **opt-in and no gate runs it**.

What no longer fails, and why: a byte change in `gopls stage`'s stdout or stderr other than
the frozen refusal line (nothing parses that output; ADR 0017 freezes output only where a
consumer parses it -- the writer calls the stager in process, and the writer's own refusal
line is frozen in its suite), and a difference from the deleted Python stager on a fixture
input this table does not hold.

The OS boundary is unchanged (#254 ruling G2). The fixture stager is a shipped-binary build
that this suite spawns with a stated environment (PATH, HOME, LANG, TMPDIR; `GITHUB_ACTIONS`
absent on purpose), and what the boundary does and does not prove is CONTRIBUTING's
paragraph. Paths are absolute (`Path.resolve()`), so a checkout reached through a symlinked
prefix gives the same answer (ruling R-e).
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import traceback

sys.dont_write_bytecode = True

ROOT = pathlib.Path(__file__).resolve().parents[2]
FIXTURES = pathlib.Path(__file__).resolve().parent / 'fixtures' / 'gopls-closure'
DATA = ROOT / 'examples/layers/go-dev/data/gopls-closure'
DOCKERFILE = ROOT / 'examples/layers/go-dev/Dockerfile'
REGISTER_MODULE = ROOT / 'examples/layers/rust-dev/helper'
DATA_FILES = ('go.mod', 'go.sum', 'gopls.go.mod', 'pin.json', 'THIRD_PARTY_LICENSES')
# The last run in which a second implementation still existed. Both constants are fixed on
# purpose: moving them would claim a comparison that can no longer happen.
VERIFIED_ON = '2026-12-10'
VERIFIED_AT = '26c0950'
FROZEN = FIXTURES / 'frozen-stage.json'
FROZEN_SUMMARY = (f'frozen: claims about the Go programs, last compared with a second '
                  f'implementation on {VERIFIED_ON} ({VERIFIED_AT})')

# The one substitution a frozen refusal line declares, beside the date it was frozen on so
# it cannot be read as a per-case convenience.
#
# A refusal line is the writer's own prefix followed by the `go` child's diagnostic on the
# same line, and that diagnostic names the platform the child ran on
# (`go: downloading go1.28.0 (darwin/arm64)`). The platform is not a claim of this
# repository: the same stager on another host prints its own, and #254's Linux leg is what
# found it. One token replaces it, and `frozen_line` is the only function that applies it --
# the same one that recorded the value and the one that reads it, so a second grammar of
# the same text cannot appear.
FROZEN_TARGET = '<TARGET>'
FROZEN_TARGET_PATTERN = re.compile(
    r'\b(?:aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|'
    r'plan9|solaris|wasip1|windows)/(?:386|amd64|arm|arm64|loong64|mips|mips64|mips64le|'
    r'mipsle|ppc64|ppc64le|riscv64|s390x|wasm)\b')

# The families and their floors. Each floor is the count this step's own green run
# printed (#254 S4, plan §6.2): a family below it is a rule that went missing, not a
# smaller table. `deterministic files` and `frozen comparisons` are the two the plan
# calls "the count S4 prints".
FAMILIES = {
    'cases': 13,
    'accepted': 3,
    'refused': 10,
    'request decisions': 13,
    'request rule control': 5,
    'deterministic files': 8,
    'frozen comparisons': 60,
}

# `frozen-stage.json`: what the Go stager observed while the comparison was still live.
# The committed suite only reads it: it was recorded by S1 while the stager comparison
# was still live.
FROZEN_DOCUMENT: dict = {}
PINNED_RELEASE = 'v0.0.1'
# The one case whose refusal retains the proposal it staged: its tree is frozen too.
RETAINING_REFUSAL = 'a graph change without a review retains a proposal'

sys.path.insert(0, str(FIXTURES))
import fixture as fixture_module  # noqa: E402
import writer_tree  # noqa: E402
import proxy as proxy_module  # noqa: E402,F401 - the fixture builds and owns the listener

Failures: list[str] = []


def check(name: str, condition: bool, detail: str = '') -> bool:
    if condition:
        return True
    Failures.append(f'{name}: {detail}' if detail else name)
    return False


def go_environment(go_root: pathlib.Path, *, ci: bool = False) -> dict[str, str]:
    env = {
        'PATH': f'{go_root / "bin"}:/usr/bin:/bin',
        'HOME': os.environ.get('HOME', '/tmp'),
        'LANG': 'C',
        'TMPDIR': os.environ.get('TMPDIR', '/tmp'),
    }
    if ci:
        env['GITHUB_ACTIONS'] = 'true'
    return env


def go_stage(binary: pathlib.Path, fixture, go_root: pathlib.Path, arguments: list[str], *,
             ci: bool = False, fixture_build: bool = True):
    """Run the Go staging verb as a child of this suite."""
    argv = [str(binary), 'gopls', 'stage', *arguments]
    if fixture_build:
        argv.extend(['--fixture-proxy', fixture.proxy.url(), '--fixture-sumdb', 'off'])
    result = subprocess.run(argv, cwd=str(ROOT), env=go_environment(go_root, ci=ci),
                            capture_output=True, text=True, timeout=1800)
    return result.returncode, result.stdout, result.stderr


def build_binary(workspace: pathlib.Path, name: str, *, fixture: bool) -> pathlib.Path:
    """Build one `avm-pin` variant from this checkout, in vendor mode and offline."""
    target = workspace / 'bin' / name
    target.parent.mkdir(parents=True, exist_ok=True)
    argv = ['go', 'build', '-trimpath', '-buildvcs=false', '-o', str(target)]
    if fixture:
        argv.extend(['-tags', 'example_fixture'])
    argv.append('./cmd/avm-pin')
    env = {**os.environ, 'GOFLAGS': '-mod=vendor', 'GOPROXY': 'off', 'GOTOOLCHAIN': 'auto',
           'CGO_ENABLED': '0'}
    result = subprocess.run(argv, cwd=str(ROOT), env=env, capture_output=True, text=True)
    if result.returncode != 0:
        raise SystemExit(f'gopls-stage-parity: cannot build {name}: '
                         f'{result.stderr.strip() or result.stdout.strip()}')
    return target


def guarded_register() -> None:
    """Owner ruling G2: the import register runs before any fixture child is built."""
    result = subprocess.run(
        ['go', 'test', '-count=1', '-run',
         'TestImportsAreReviewed|TestImportBoundaryControls', '.'], cwd=str(REGISTER_MODULE),
        capture_output=True, text=True,
        env={**os.environ, 'GOFLAGS': '-mod=vendor', 'GOPROXY': 'off', 'GOTOOLCHAIN': 'auto'})
    if result.returncode != 0:
        raise SystemExit('gopls-stage-parity: the guarded-import register refused this tree; '
                         f'no fixture child was built:\n{result.stdout}{result.stderr}')


def staging_forbidden(paths: list[str]) -> list[str]:
    """Paths neither writer may ask for while staging.

    A version list is not on this list: resolution is exactly where a version may be
    chosen, and `go get` asks for one. What may never happen is a checksum-database
    lookup (the record's sum-database column is the committed determination, and the
    fixture's key is off), a `@latest` query (a moving target), or a toolchain module
    download (`GOTOOLCHAIN` names the pin, so a different compiler cannot be selected).
    """
    forbidden = []
    for path in paths:
        if '/sumdb/' in path or path.endswith('/@latest'):
            forbidden.append(path)
        elif path.startswith('/golang.org/toolchain'):
            forbidden.append(path)
    return forbidden


def module_requests(paths: list[str]) -> set[str]:
    """The module objects two runs asked the proxy for: `.info`, `.mod` and `.zip` paths.

    Version-list probes are excluded: a resolution may ask for one and this suite is
    comparing what each writer selected, not how its compiler walked there.
    """
    objects = set()
    for path in paths:
        if '/@v/' not in path or path.endswith('/@v/list') or path.endswith('/@latest'):
            continue
        objects.add(path)
    return objects


def tree(root: pathlib.Path) -> dict[str, tuple[bytes, int]]:
    """Everything a run wrote under root: relative path -> (bytes, mode).

    Directories are entries too, keyed with a trailing slash and empty bytes, so an
    extra empty directory or a directory mode difference is visible. Only the
    regular-file, symlink and directory kinds are observed; ownership, timestamps and
    extended attributes are not compared anywhere in this suite.
    """
    if not root.exists():
        return {}
    found = {}
    for path in sorted(root.rglob('*')):
        relative = path.relative_to(root).as_posix()
        mode = path.lstat().st_mode & 0o777
        if path.is_symlink():
            found[relative] = (b'symlink:' + os.readlink(path).encode(), mode)
        elif path.is_file():
            found[relative] = (path.read_bytes(), mode)
        elif path.is_dir():
            found[relative + '/'] = (b'', mode)
    return found


def frozen_bytes(raw: bytes, workspace: pathlib.Path) -> bytes:
    """The declared text normalization, applied to a staged file before it is hashed.

    A staged file is a committed record; nothing in it depends on where the run happened,
    and this makes that a measured claim rather than an assumption. The workspace prefix is
    the only substitution, and the suite runs from two workspaces to prove it suffices.
    """
    for prefix in {str(workspace), os.path.realpath(workspace)}:
        raw = raw.replace(prefix.encode(), b'<WS>')
    return raw


def frozen_line(stderr: str, workspace: pathlib.Path) -> 'str | None':
    """The first stderr line, normalized; None for an accepting run.

    Three declared substitutions, and this is the only function that makes them -- the
    recorder and the comparison both come through here: the case's workspace prefix becomes
    `<WS>`, and a `GOOS/GOARCH` inside the `go` child's diagnostic becomes `FROZEN_TARGET`
    (see the constant).
    """
    lines = stderr.splitlines()
    if not lines:
        return ''
    line = lines[0]
    for prefix in {str(workspace), os.path.realpath(workspace)}:
        line = line.replace(prefix, '<WS>')
    return FROZEN_TARGET_PATTERN.sub(FROZEN_TARGET, line)


def frozen_tree(root: pathlib.Path, workspace: pathlib.Path) -> dict[str, list[str]]:
    """The staged tree as `frozen-stage.json` holds it: digest (or `dir`) and octal mode.

    The staged `Dockerfile` is not frozen: its expectation is derived from the input
    Dockerfile's bytes, which S10 edits, so freezing it would freeze a comment.
    """
    found = {}
    for name, (raw, mode) in tree(root).items():
        if name == 'Dockerfile':
            continue
        digest = 'dir' if name.endswith('/') else \
            hashlib.sha256(frozen_bytes(raw, workspace)).hexdigest()
        found[name] = [digest, f'{mode:04o}']
    return found


def frozen_observation(case: Case, workspace: pathlib.Path, status: int,
                       stderr: str, paths: list[str], out: pathlib.Path) -> dict:
    """One entry of `frozen-stage.json`: what the Go stager did, in the frozen shape."""
    keeps_tree = status == 0 or case.name == RETAINING_REFUSAL
    return {
        'status': status,
        'refusal_line': frozen_line(stderr, workspace) if status != 0 else None,
        'tree': frozen_tree(out, workspace) if keeps_tree else None,
        'module_objects': sorted(module_requests(paths)) if status == 0 else None,
    }


def assert_frozen(case: Case, workspace: pathlib.Path, status: int,
                  stderr: str, paths: list[str], out: pathlib.Path) -> int:
    """Hold the run to the observation frozen while the comparison was still live.

    Returns how many frozen fields were compared, so the summary line counts evidence
    rather than cases.
    """
    frozen = FROZEN_DOCUMENT.get(case.name)
    if not check(f'frozen-stage.json has no entry for {case.name!r}',
                 frozen is not None):
        return 0
    compared = 1
    check(f'{case.name}: the status is the frozen status',
          status == frozen['status'], f'{status}, frozen {frozen["status"]}')
    compared += 1
    observed_line = frozen_line(stderr, workspace) if status != 0 else None
    check(f'{case.name}: the refusal line is the frozen line',
          observed_line == frozen['refusal_line'],
          f'{observed_line!r}, frozen {frozen["refusal_line"]!r}')
    if observed_line is not None and FROZEN_TARGET_PATTERN.search(stderr):
        # The token is only a normalization if it was actually applied: a frozen value
        # re-recorded without it carries a host string, and this is what says so. It also
        # holds the next case that appends a child diagnostic to the same rule.
        check(f'{case.name}: the frozen refusal line carries the platform token',
              FROZEN_TARGET in (frozen['refusal_line'] or ''),
              f'{frozen["refusal_line"]!r}')
    if frozen['tree'] is not None:
        observed = frozen_tree(out, workspace)
        check(f'{case.name}: the staged tree is the frozen tree',
              observed == frozen['tree'], frozen_tree_difference(observed, frozen['tree']))
        compared += len(frozen['tree'])
    if frozen['module_objects'] is not None:
        observed = sorted(module_requests(paths))
        check(f'{case.name}: the module objects are the frozen objects',
              observed == frozen['module_objects'],
              f'{observed}, frozen {frozen["module_objects"]}')
        compared += 1
    return compared


def frozen_tree_difference(observed: dict, frozen: dict) -> str:
    problems = []
    for name in sorted(set(observed) | set(frozen)):
        if name not in frozen:
            problems.append(f'{name} only in the run')
        elif name not in observed:
            problems.append(f'{name} only in frozen-stage.json')
        elif observed[name] != frozen[name]:
            problems.append(f'{name}: run {observed[name]} frozen {frozen[name]}')
        if len(problems) >= 6:
            problems.append('...')
            break
    return '; '.join(problems)


class Case:
    """One staging comparison: the same release, the same fixture, both writers."""

    def __init__(self, name: str, *, release: str, current: 'pathlib.Path | None' = None,
                 review: 'tuple[str, str] | None' = None,
                 withhold: 'tuple[str, str, str] | None' = None, out_exists: bool = False,
                 ci: bool = False, expect: str = 'accept',
                 compiler: 'str | None' = None,
                 expect_forbidden: bool = False):
        self.name = name
        self.release = release
        self.current = current
        self.review = review
        self.withhold = withhold
        self.out_exists = out_exists
        self.ci = ci
        self.expect = expect
        # A case may name a compiler other than the fixture's. That is how a request on
        # the forbidden list is produced for real: `GOTOOLCHAIN=go1.28.0` makes the
        # pinned `go` child ask the proxy for the toolchain module, which must be
        # reported by staging_forbidden rather than passing unseen.
        self.compiler = compiler or fixture_module.PINNED_GO
        self.expect_forbidden = expect_forbidden
        # Every case must decide the request rule; main() holds the total.
        self.request_decisions = 0

    def arguments(self, current: str, out: pathlib.Path) -> list[str]:
        arguments = ['--gopls', self.release, '--go', self.compiler, '--current',
                     current, '--out', str(out)]
        if self.review is not None:
            arguments.extend(['--review-determination', self.review[0], '--reviewer',
                              self.review[1]])
        return arguments


def run_case(case: Case, fixture, go_root: pathlib.Path,
             workspace: pathlib.Path) -> tuple[int, int]:
    """Run one case through the shipped stager and hold it to the frozen observation."""
    root = workspace / 'cases' / case.name.replace(' ', '-').replace('/', '-')
    root.mkdir(parents=True, exist_ok=True)
    out = root / 'out'
    current = str(case.current) if case.current is not None else str(root / 'no-current')
    if case.out_exists:
        out.mkdir(exist_ok=True)
    arguments = case.arguments(current, out)
    fixture.proxy.clear_requests()
    if case.withhold is not None:
        fixture.proxy.withhold(*case.withhold)
    try:
        go_status, go_stdout, go_stderr = go_stage(
            fixture.writer, fixture, go_root, [*arguments, '--dockerfile', str(DOCKERFILE)],
            ci=case.ci)
        go_paths = fixture.proxy.requested_paths()
        go_requests = len(go_paths)
    finally:
        if case.withhold is not None:
            fixture.proxy.faults.pop(
                f'/{case.withhold[0]}/@v/{case.withhold[1]}.{case.withhold[2]}', None)

    compared = assert_frozen(case, workspace, go_status, go_stderr, go_paths, out)
    if case.expect == 'accept':
        check(f'{case.name}: the stager accepted', go_status == 0,
              f'go {go_status}\ngo stderr:\n{go_stderr[-900:]}')
        check(f'{case.name}: the stager made requests', go_requests > 0,
              'the recorder saw nothing: an empty request log is not evidence')
    if case.expect == 'refuse':
        check(f'{case.name}: the stager refused non-zero', go_status != 0,
              f'go {go_status}')
    # The forbidden rule is decided once per case, whichever way the verdict went: a
    # refusing case is exactly where a fallback request would hide. The decision is
    # counted, so deleting this block is red rather than silent.
    forbidden = staging_forbidden(go_paths)
    case.request_decisions += 1
    if case.expect_forbidden:
        check(f'{case.name}: the run asked for the toolchain module',
              any(path.startswith('/golang.org/toolchain') for path in go_paths),
              str(go_paths[:4]))
        check(f'{case.name}: the toolchain request is on the forbidden list',
              bool(forbidden), str(go_paths[:4]))
    else:
        for path in forbidden:
            check(f'{case.name}: the run made a forbidden request', False, path)
    if case.expect == 'ci':
        check(f'{case.name}: CI is refused with status 2', go_status == 2, f'{go_status}')
        check(f'{case.name}: the CI refusal made no request', go_requests == 0,
              f'{go_requests}')
    if case.out_exists:
        check(f'{case.name}: nothing was written into the existing --out', not tree(out),
              'a run wrote into an existing --out')
    if go_status == 0 or case.name == RETAINING_REFUSAL:
        compared += dockerfile_expectation(case, out)
    return compared, go_status


def dockerfile_expectation(case: Case, out: pathlib.Path) -> int:
    """The staged Dockerfile is the input with only the release slot replaced.

    Derived rather than frozen: the input is the real layer Dockerfile, whose comments are
    edited for reasons that have nothing to do with staging, and freezing a comment would
    make this suite fail on an edit that cannot change a stage.
    """
    staged = (out / 'Dockerfile').read_bytes() if (out / 'Dockerfile').is_file() else None
    source = DOCKERFILE.read_bytes()
    expected_lines = []
    for line in source.split(b'\n'):
        if line.startswith(b'ARG GOPLS_VERSION='):
            expected_lines.append(f'ARG GOPLS_VERSION={case.release}'.encode())
        else:
            expected_lines.append(line)
    expected = b'\n'.join(expected_lines)
    check(f'{case.name}: the staged Dockerfile is the input with only '
          f'ARG GOPLS_VERSION={case.release}', staged == expected,
          f'staged {len(staged) if staged is not None else "absent"}B, '
          f'expected {len(expected)}B')
    return 1


def request_rule_control() -> int:
    """The request rule's own witness: each forbidden shape is reported, a list is not.

    Without this, "no forbidden request" could be a checker that reports nothing on any
    input. The live arm of the rule is the toolchain case in the table.
    """
    expectations = [
        ('/sumdb/lookup/example.test/dep@v1.0.0', True),
        ('/golang.org/toolchain/@v/v0.0.1-go1.28.0.darwin-arm64.info', True),
        ('/example.test/dep/@latest', True),
        ('/example.test/dep/@v/list', False),
        ('/example.test/dep/@v/v1.0.0.zip', False),
    ]
    for path, forbidden in expectations:
        check(f'the request rule reports {path!r} correctly',
              bool(staging_forbidden([path])) == forbidden, path)
    return len(expectations)


def corpus(fixture, workspace: pathlib.Path) -> list[Case]:
    """The declared table. Every case runs; none is conditional."""
    # The first adoption is also the record later cases derive from, staged once
    # through the real Python stager as the pins suite does.
    adopted = fixture.stage('v0.0.1', name='adopted')
    partial = workspace / 'partial'
    shutil.copytree(adopted, partial)
    (partial / 'pin.json').unlink()
    return [
        Case('first adoption with a dated review', release='v0.0.1',
             review=(fixture_module.REVIEWED_ON, fixture_module.REVIEWER)),
        Case('a rerun of the committed release carries the review', release='v0.0.1',
             current=adopted),
        Case('a graph change without a review retains a proposal', release='v0.0.3',
             current=adopted, expect='refuse'),
        Case('a graph change with a dated review', release='v0.0.3', current=adopted,
             review=('2026-02-03', 'second-reviewer')),
        Case('the adoption restriction refuses an unknown leaf', release='v0.0.2',
             current=adopted, review=('2026-02-04', 'second-reviewer'), expect='refuse'),
        Case('a module without a root notice is an unreviewed layout', release='v0.0.5',
             current=adopted, review=('2026-02-05', 'second-reviewer'), expect='refuse'),
        Case('a module whose only notice is nested is an unreviewed layout',
             release='v0.0.6', current=adopted, review=('2026-02-05', 'second-reviewer'),
             expect='refuse'),
        Case('the signature inventory refuses a version it has not seen', release='v0.0.7',
             current=adopted, review=('2026-02-06', 'second-reviewer'), expect='refuse'),
        Case('a withheld module object fails resolution', release='v0.0.3', current=adopted,
             review=('2026-02-03', 'second-reviewer'),
             withhold=(fixture_module.LEAF, 'v1.0.0', 'zip'), expect='refuse'),
        Case('partial pinned state is refused', release='v0.0.1', current=partial,
             review=(fixture_module.REVIEWED_ON, fixture_module.REVIEWER), expect='refuse'),
        Case('an existing --out is refused', release='v0.0.1', out_exists=True,
             review=(fixture_module.REVIEWED_ON, fixture_module.REVIEWER), expect='refuse'),
        Case('CI refuses before any child', release='v0.0.1', ci=True, expect='ci'),
        # The one case whose recorder must see a path on the forbidden list: `--go`
        # names a compiler this host does not have, so the pinned `go` child asks the
        # proxy for the toolchain module before the writer can refuse. It is the live
        # arm of the request rule; the synthetic control below holds the checker itself.
        Case('a compiler the host does not have asks for its toolchain', release='v0.0.1',
             compiler='1.28.0', expect='refuse', expect_forbidden=True),
    ]


def deterministic_reproduction(fixture, fixture_binary: pathlib.Path, go_root: pathlib.Path,
                               workspace: pathlib.Path) -> int:
    """The same release staged twice writes the same six files and the same summary."""
    compared = 0
    trees = []
    for run in ('first', 'second'):
        out = workspace / 'deterministic' / run
        arguments = ['--gopls', 'v0.0.1', '--go', fixture_module.PINNED_GO, '--current',
                     str(workspace / 'no-current'), '--out', str(out), '--dockerfile',
                     str(DOCKERFILE), '--review-determination', fixture_module.REVIEWED_ON,
                     '--reviewer', fixture_module.REVIEWER]
        status, _stdout, stderr = go_stage(fixture_binary, fixture, go_root, arguments)
        check(f'deterministic {run} run accepted', status == 0, stderr[-600:])
        trees.append(tree(out))
    first, second = trees
    check('a deterministic reproduction wrote something', bool(first), 'nothing was written')
    for name in sorted(set(first) | set(second)):
        if name not in first or name not in second:
            check(f'deterministic: {name} appears in only one run', False, name)
            continue
        compared += 1
        check(f'deterministic: {name} bytes differ between runs', first[name][0] == second[name][0])
        check(f'deterministic: {name} mode differs between runs', first[name][1] == second[name][1])
    for name in DATA_FILES:
        check(f'deterministic: the staged set carries {name}',
              f'gopls-closure/{name}' in first)
    check('deterministic: the staged set carries the Dockerfile', 'Dockerfile' in first)
    return compared


def same_release(shipped: pathlib.Path, go_root: pathlib.Path) -> int:
    """The reviewed release staged for real by the shipped build, against the committed six.

    The committed paths are the bytes a same-release stage must reproduce. Needs the
    reviewed proxy, so it is opt-in and no gate runs it.
    """
    pinned = json.loads((DATA / 'pin.json').read_text())
    release, compiler = pinned['gopls'], pinned['go']
    root = pathlib.Path(tempfile_directory()) / f'gopls-stage-same-release.{os.getpid()}'
    shutil.rmtree(root, ignore_errors=True)
    root.mkdir(parents=True)
    compared = 0
    out = root / 'staged'
    status, stdout, stderr = go_stage(
        shipped, None, go_root,
        ['--gopls', release, '--go', compiler, '--current', str(DATA), '--out', str(out),
         '--dockerfile', str(DOCKERFILE)], fixture_build=False)
    check('same release: accepted', status == 0, stderr[-900:])
    if status != 0:
        return compared
    for name in DATA_FILES:
        compared += 1
        check(f'same release: {name} differs from the committed bytes',
              (out / 'gopls-closure' / name).read_bytes() == (DATA / name).read_bytes())
    compared += 1
    check('same release: the Dockerfile differs from the committed file',
          (out / 'Dockerfile').read_bytes() == DOCKERFILE.read_bytes())
    check('same release: the run carried the committed review', 'carried=True' in stdout,
          stdout[-600:])
    return compared


def tempfile_directory() -> str:
    return os.environ.get('TMPDIR', '/tmp')


def load_frozen(path: pathlib.Path) -> dict:
    """`frozen-stage.json`, shape-checked: a malformed entry is red, never a skipped check."""
    document = json.loads(path.read_text()) if path.is_file() else {}
    check('frozen-stage.json is an object of case observations',
          isinstance(document, dict) and bool(document), f'{path}')
    for name, entry in document.items():
        shape = (isinstance(entry, dict) and isinstance(entry.get('status'), int)
                 and isinstance(entry.get('refusal_line'), (str, type(None)))
                 and isinstance(entry.get('tree'), (dict, type(None)))
                 and isinstance(entry.get('module_objects'), (list, type(None))))
        check(f'frozen-stage.json entry {name!r} has the frozen shape', bool(shape),
              str(entry)[:200])
    return document


def main() -> int:
    global FROZEN_DOCUMENT
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--go-root', required=True,
                        help='the selected Go root (absolute) the fixture children use')
    parser.add_argument('--same-release', action='store_true',
                        help='also stage the reviewed v0.23.0 with the production proxy '
                             '(needs the network; never in the contracts gate)')
    parser.add_argument('--work', help='a scratch directory to reuse (default: a new one)')
    arguments = parser.parse_args()
    print(FROZEN_SUMMARY)
    FROZEN_DOCUMENT = load_frozen(FROZEN)
    go_root = pathlib.Path(arguments.go_root)
    if not go_root.is_absolute() or not (go_root / 'bin' / 'go').is_file():
        print(f'gopls-stage-parity: --go-root must be an absolute Go root: {go_root}',
              file=sys.stderr)
        return 2
    workspace = (pathlib.Path(arguments.work)
                 if arguments.work else pathlib.Path(tempfile_directory())
                 / f'gopls-stage-parity.{os.getpid()}')
    shutil.rmtree(workspace, ignore_errors=True)
    workspace.mkdir(parents=True)
    comparisons = 0
    counts = {family: 0 for family in FAMILIES}
    try:
        guarded_register()
        # One builder for the fixture writer (#254 S4): the copies this suite, the pins
        # suite, the maintenance suite and the writer suite used to carry are gone.
        fixture = fixture_module.build(workspace / 'fixture', go_root,
                                       writer=writer_tree.build_fixture_writer(go_root))
        try:
            cases = corpus(fixture, workspace)
            declared = {case.name for case in cases}
            counts['cases'] = len(cases)
            check('every frozen entry is a declared case',
                  set(FROZEN_DOCUMENT) <= declared,
                  str(sorted(set(FROZEN_DOCUMENT) - declared)))
            check('every declared case has a frozen entry',
                  declared <= set(FROZEN_DOCUMENT),
                  str(sorted(declared - set(FROZEN_DOCUMENT))))
            for case in cases:
                compared, status = run_case(case, fixture, go_root, workspace)
                comparisons += compared
                if status == 0:
                    counts['accepted'] += 1
                else:
                    counts['refused'] += 1
            counts['request rule control'] = request_rule_control()
            counts['request decisions'] = sum(case.request_decisions for case in cases)
            check('the request rule was decided once per case',
                  counts['request decisions'] == len(cases),
                  f"{counts['request decisions']} decisions for {len(cases)} cases")
            counts['deterministic files'] = deterministic_reproduction(
                fixture, fixture.writer, go_root, workspace)
            counts['frozen comparisons'] = comparisons
        finally:
            fixture.proxy.close()
        if arguments.same_release:
            shipped = build_binary(workspace, 'avm-pin', fixture=False)
            comparisons += same_release(shipped, go_root)
    finally:
        if not Failures:
            shutil.rmtree(workspace, ignore_errors=True)
    for family, floor in FAMILIES.items():
        line = f"family '{family}': {counts[family]}, floor {floor}"
        print(line)
        if counts[family] < floor or counts[family] == 0:
            Failures.append(line)
    if Failures:
        for failure in Failures:
            print(f'gopls-stage-parity: {failure}', file=sys.stderr)
        return 1
    print(f'gopls-stage-parity: {len(cases)} cases, {counts["accepted"]} accepted, '
          f'{counts["refused"]} refused, {comparisons} frozen comparisons, all closed')
    return 0


if __name__ == '__main__':
    sys.exit(main())
