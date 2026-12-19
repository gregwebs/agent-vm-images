#!/usr/bin/env python3
"""Deterministic release interface controls, without Docker or network.

The release programs live in the Go avm-release binary (ADR 0017). This suite
keeps the public entry-point and external-tool controls; the in-process module
tables moved to Go tests in internal/release.
"""
from __future__ import annotations

import gzip
import hashlib
import importlib.util
import inspect
import io
import json
import os
import platform
import re
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import tokenize
import unittest
from collections.abc import Iterator
from dataclasses import replace
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
SOURCE = 'https://github.com/gregwebs/agent-vm-images'
REPO = 'gregwebs/agent-vm-images'
MANIFEST = 'application/vnd.oci.image.manifest.v1+json'
INDEX = 'application/vnd.oci.image.index.v1+json'
CONFIG = 'application/vnd.oci.image.config.v1+json'
SELECTIONS = {'codex', 'opencode', 'claude', 'copilot', 'agy', 'dsh', 'pnpm', 'pi', 'pi-claude-bridge',
              'opencode-claude'}
SLSA = 'https://slsa.dev/provenance/v1'
SPDX = 'https://spdx.dev/Document'
IMAGE = 'ghcr.io/gregwebs/agent-vm-standard'

def module(name: str, directory: str = 'script/release'):
    spec = importlib.util.spec_from_file_location(name, ROOT / directory / (name + '.py'))
    loaded = importlib.util.module_from_spec(spec)
    sys.modules[name] = loaded
    spec.loader.exec_module(loaded)
    return loaded


trace2_children = module('trace2_children', 'script/test')


_FIXTURE_BINARY = None


def fixture_release_binary() -> str:
    global _FIXTURE_BINARY
    if _FIXTURE_BINARY:
        return _FIXTURE_BINARY
    target = ROOT / 'target' / 'avm-release-bin'
    target.mkdir(parents=True, exist_ok=True)
    output = target / 'avm-release-fixture'
    subprocess.run(['go', 'build', '-tags', 'release_fixture', '-o', str(output), './cmd/avm-release'],
                   cwd=ROOT, env=dict(os.environ, GOFLAGS='-mod=vendor'), check=True)
    _FIXTURE_BINARY = str(output)
    return _FIXTURE_BINARY


def install_fixture_binary(checkout: Path) -> None:
    target = checkout / 'target' / 'avm-release-bin'
    target.mkdir(parents=True, exist_ok=True)
    destination = target / 'avm-release'
    if destination.exists() or destination.is_symlink():
        destination.unlink()
    source = fixture_release_binary()
    try:
        os.link(source, destination)
    except OSError:
        shutil.copy2(source, destination)
    destination.chmod(0o755)
    gitignore = checkout / '.gitignore'
    if not gitignore.exists():
        gitignore.write_text('target/\n')


class Sha:
    def __init__(self, value: str):
        self.value = value

    def __str__(self) -> str:
        return self.value


def hash_file(path):
    data = Path(path).read_bytes()
    return Sha('sha256:' + hashlib.sha256(data).hexdigest()), len(data)


def read_json(path):
    return json.loads(Path(path).read_bytes())


def atomic_json(path, value):
    Path(path).write_text(json.dumps(value, indent=2) + '\n')


def parse_version(text):
    if not isinstance(text, str) or not re.fullmatch(
            r'(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)', text):
        raise ValueError('invalid stable image version')
    return text


def spdx_predicate_type(sbom):
    parts = str(sbom.get('spdxVersion', '')).split('-')
    if len(parts) != 2 or parts[0] != 'SPDX' or not parts[1]:
        raise ValueError('SPDX document must declare spdxVersion as SPDX-<version>')
    return f'{SPDX}/v{parts[1]}'


class Descriptor:
    def __init__(self, data):
        self.digest = Sha(data['digest'])
        self.size = data['size']
        self.media_type = data['media_type']

    def json(self):
        return {'digest': self.digest.value, 'size': self.size, 'media_type': self.media_type}

    def blob(self, layout):
        return Path(layout) / 'blobs/sha256' / self.digest.value[7:]


class Graph:
    def __init__(self, data):
        self.data = data
        self.arch = data['architecture']
        self.manifest = Descriptor(data['manifest'])
        self.config = Descriptor(data['config'])
        self.layers = [Descriptor(x) for x in data['layers']]
        self.diff_ids = [Sha(x) for x in data['diff_ids']]

    def json(self):
        return self.data


class Part:
    def __init__(self, data):
        self.name = data['name']
        self.sha256 = Sha(data['sha256'])
        self.size = data['size']

    def json(self):
        return {'name': self.name, 'sha256': self.sha256.value, 'size': self.size}


class PlatformInventory:
    def __init__(self, data):
        self.data = data
        self.graph = Graph(data['graph'])
        self.archive = Part(data['archive'])
        self.parts = tuple(Part(x) for x in data['parts'])
        self.sbom = Part(data['sbom'])
        self.version = data['version']
        self.source_sha = data['source_sha']
        self.run_id = data['build_run_id']
        self.run_attempt = data['build_run_attempt']
        self.invocation_url = data['invocation_url']
        self.selections = tuple(sorted(data['selections'].items()))

    def json(self):
        return self.data


class ReleaseMetadata:
    def __init__(self, version, source_sha, run_id, run_attempt, index_digest, platforms):
        self.version = version
        self.source_sha = source_sha
        self.run_id = run_id
        self.run_attempt = run_attempt
        self.index_digest = index_digest
        self.platforms = tuple(platforms)

    def platform(self, arch):
        return next(x for x in self.platforms if x.graph.arch == arch)

    def json(self):
        return {'schema_version': 1, 'product': 'standard', 'version': self.version,
                'source_sha': self.source_sha, 'source_url': SOURCE,
                'release_tag': 'v' + self.version, 'build_run_id': self.run_id,
                'build_run_attempt': self.run_attempt,
                'invocation_url': f'{SOURCE}/actions/runs/{self.run_id}/attempts/{self.run_attempt}',
                'index_digest': self.index_digest.value,
                'platforms': [p.json() for p in self.platforms]}


def asset(path):
    digest, size = hash_file(path)
    return Part({'name': Path(path).name, 'sha256': digest.value, 'size': size})


def checksums(out, names, *, filename='SHA256SUMS'):
    lines = [f'{hash_file(Path(out) / name)[0].value[7:]}  {name}\n' for name in names]
    (Path(out) / filename).write_text(''.join(lines))


def selections():
    output = subprocess.check_output([fixture_release_binary(), 'selections'], cwd=ROOT)
    return json.loads(output)


def reply(status, body, headers=None):
    return (status, headers or {}, json.dumps(body).encode())


def make_layout(layout: Path, arch: str = 'arm64'):
    layout.mkdir()
    (layout / 'blobs/sha256').mkdir(parents=True)

    def blob(data: bytes, media: str) -> dict:
        digest = 'sha256:' + hashlib.sha256(data).hexdigest()
        (layout / 'blobs/sha256' / digest[7:]).write_bytes(data)
        return {'mediaType': media, 'size': len(data), 'digest': digest}

    raw = [b'rootfs-one']
    layers = [blob(gzip.compress(x, mtime=0),
                   'application/vnd.oci.image.layer.v1.tar+gzip') for x in raw]
    config = {'os': 'linux', 'architecture': arch,
              'rootfs': {'type': 'layers',
                         'diff_ids': ['sha256:' + hashlib.sha256(x).hexdigest() for x in raw]},
              'config': {'User': '12345:23456', 'Env': ['HOME=/tmp']}}
    config_desc = blob(json.dumps(config, separators=(',', ':')).encode(), CONFIG)
    manifest = {'schemaVersion': 2, 'mediaType': MANIFEST, 'config': config_desc, 'layers': layers}
    root = blob(json.dumps(manifest, separators=(',', ':')).encode(), MANIFEST)
    root['platform'] = {'os': 'linux', 'architecture': arch}
    root['annotations'] = {'org.opencontainers.image.ref.name': 'standard'}
    (layout / 'index.json').write_text(json.dumps(
        {'schemaVersion': 2, 'mediaType': INDEX, 'manifests': [root]}, separators=(',', ':')))
    (layout / 'oci-layout').write_text('{"imageLayoutVersion":"1.0.0"}')
    graph_path = layout.parent / (layout.name + '-graph.json')
    subprocess.run([fixture_release_binary(), 'content', 'inventory', '--layout', str(layout),
                    '--arch', arch, '--output', str(graph_path)], check=True, capture_output=True)
    graph = Graph(read_json(graph_path))
    graph_path.unlink()
    return graph


def inventory_json(graph, arch: str, run: str = '264', attempt: str = '1') -> dict:
    version = '0.1.0'
    basename = f'agent-vm-standard-v{version}-linux-{arch}'
    return {'schema_version': 1, 'product': 'standard', 'version': version,
            'source_sha': 'a' * 40, 'source_url': SOURCE,
            'build_run_id': run, 'build_run_attempt': attempt,
            'invocation_url': f'{SOURCE}/actions/runs/{run}/attempts/{attempt}',
            'graph': graph.json(),
            'archive': {'name': basename + '.oci.tar', 'sha256': 'sha256:' + 'b' * 64, 'size': 1024},
            'parts': [],
            'sbom': {'name': basename + '.spdx.json', 'sha256': 'sha256:' + 'c' * 64, 'size': 1024},
            'selections': {name: '1.0.0' for name in sorted(SELECTIONS)},
            'docker_reported_id': 'sha256:' + 'd' * 64, 'docker_driver': '[]', 'docker_version': '29.5.2'}


FIXTURE_AUTHOR = ('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid')


def commit_fixture(repo: Path) -> str:
    # A commit otherwise detaches `git maintenance run --auto`, which can still be writing .git
    # when TemporaryDirectory removes it (#85). Repository config binds every git process in the
    # fixture, including the release code's; tolerant cleanup would also hide real leaks.
    # gc.auto=0 covers older git, where commit ran gc --auto itself. A global core.fsmonitor=true
    # (Scalar sets it) makes the first index read detach `git fsmonitor--daemon` into .git (#89).
    # FixtureRepositoryTests then reads the suite's own sources for git init/commit outside this
    # function, so a hand-rolled fixture fails there rather than flaking here. That census is a
    # source-shape assertion, not a behaviour test: a legitimate new pattern (a shell fixture, a
    # clone) needs a reviewed HAND_ROLLED_EXEMPT entry, and it cannot see a fixture that copies
    # these pins correctly by hand.
    for argv in (['init', '-q'], ['config', 'maintenance.auto', 'false'], ['config', 'gc.auto', '0'],
                 ['config', 'core.fsmonitor', 'false'], ['add', '.'], [*FIXTURE_AUTHOR, 'commit', '-qm', 'fixture']):
        subprocess.run(['git', '-C', str(repo), *argv], check=True, capture_output=True)
    return subprocess.check_output(['git', '-C', str(repo), 'rev-parse', 'HEAD']).decode().strip()


# The subcommands that mark a hand-rolled repository: a fixture runs init before it commits, and commit is
# what starts a maintenance child.
REPOSITORY_WRITING_SUBCOMMANDS = frozenset({'init', 'commit'})

# Fixture repositories the census reviewed outside commit_fixture(): the reviewed site count, then why that
# count is right. A legitimate new hand-rolled pattern is a deliberate edit here, so the number is the
# review and not a permit for the next site in the same file.
HAND_ROLLED_EXEMPT = {
    'script/test/ci-boot-bind.sh': (3, 'pins both repositories itself, by value and by effect (#85, #92)'),
    'script/test/base-inputs.py': (2, 'commits in setUp and is removed only with the whole fixture, not next to a commit'),
    'script/test/parent-pins.py': (3, 'commits while the fixture is still in use; no commit sits next to its removal'),
    'script/test/recipe-contract-oracle.py': (1, 'init only: a repository with no commit starts no maintenance child'),
    'script/test/release-operations.py': (2, 'the #85 controls, which must re-enable maintenance to prove both directions'),
}

SITE_WORD = re.compile(r'[A-Za-z_][\w.-]*')
SITE_QUOTED = re.compile(r'"(?:[^"\\]|\\.)*"|\'[^\']*\'')
SITE_COMMENT = re.compile(r'(^|\s)#.*$')


def literal_words(token: str) -> list[str]:
    """The words a string literal contributes, prose excluded.

    An argv element ('commit') is one word. A whole-command literal ('git commit -qm x') counts only when it
    starts with git, so a docstring or a failure message that happens to name git and a commit cannot pass
    for a call site.
    """
    body = token.lstrip('rbuRBUfF')
    if body[:1] in ('"', "'"):
        body = body[1:body.rindex(body[0])] if body[0] in body[1:] else ''
    words = body.split()
    return words if len(words) == 1 or words[:1] == ['git'] else []


def shell_statements(path: Path) -> Iterator[tuple[int, list[str]]]:
    """Words per shell command; continuations joined, quoted text and comments dropped so a message is not a call."""
    words, start = [], None
    for number, line in enumerate(path.read_text().splitlines(), 1):
        if start is None:
            if not line.strip() or line.lstrip().startswith('#'):
                continue
            start = number
        words.extend(SITE_WORD.findall(SITE_QUOTED.sub(' ', SITE_COMMENT.sub(' ', line))))
        if not line.rstrip().endswith('\\'):
            yield start, words
            words, start = [], None
    if words:
        yield start, words


def python_statements(path: Path) -> Iterator[tuple[int, list[str]]]:
    """Words per logical line: the tokenizer keeps a multi-line argv literal whole where line joining would not."""
    words, start = [], None
    for token in tokenize.generate_tokens(io.StringIO(path.read_text()).readline):
        if token.type == tokenize.NEWLINE:
            if words:
                yield start, words
            words, start = [], None
        elif token.type in (tokenize.NAME, tokenize.STRING):
            start = token.start[0] if start is None else start
            words.extend([token.string] if token.type == tokenize.NAME else literal_words(token.string))
    if words:
        yield start, words


def hand_rolled_repository_sites() -> dict[str, list[int]]:
    """Suite source statements (Python and shell; an .mjs suite is not scanned) that name git and write a repository."""
    helper_file = Path(inspect.getsourcefile(commit_fixture)).resolve().relative_to(ROOT).as_posix()
    helper_source, helper_first = inspect.getsourcelines(commit_fixture)
    helper_lines = set(range(helper_first, helper_first + len(helper_source)))
    sites: dict[str, list[int]] = {}
    for path in sorted(p for p in (ROOT / 'script/test').rglob('*') if p.suffix in ('.py', '.sh')):
        name = path.relative_to(ROOT).as_posix()
        statements = shell_statements(path) if path.suffix == '.sh' else python_statements(path)
        for line, words in statements:
            if name == helper_file and line in helper_lines:
                continue
            # git must be named before its subcommand: `rev-parse '^{commit}'` and prose are not call sites.
            if any(word == 'git' and REPOSITORY_WRITING_SUBCOMMANDS.intersection(words[index + 1:])
                   for index, word in enumerate(words)):
                sites.setdefault(name, []).append(line)
    return sites


HELPER_CONTEXT = 'fixture-helper-context'


def fixture_helper_context(argv):
    """The host helper build's reply, or None when `argv` is a different command."""
    if any(str(argument).endswith('script/build/recipe-contract.sh') for argument in argv):
        return (HELPER_CONTEXT + '\n').encode()
    return None


def build_repo(base: Path) -> tuple[Path, str]:
    """A disposable checkout the real build CLI can run against."""
    repo = base / 'repo'
    repo.mkdir()
    shutil.copytree(ROOT / 'images', repo / 'images')
    shutil.copytree(ROOT / 'script/release', repo / 'script/release',
                    ignore=shutil.ignore_patterns('__pycache__'))
    # committed_version() compares against the checked-in file, so pin the
    # fixture's own version instead of tracking the repository's bump.
    (repo / 'images/standard/version').write_text('0.1.0\n')
    return repo, commit_fixture(repo)


def fsmonitor_daemon_builtin() -> bool:
    # Linux builds may lack the backend; there core.fsmonitor=true spawns nothing, so the hazard cannot occur.
    options = subprocess.check_output(['git', 'version', '--build-options']).decode()
    return 'feature: fsmonitor--daemon' in options.splitlines()


# Bounds every `fsmonitor--daemon` call, `status` included; git's own wait inside `stop` for the daemon
# to quit is unbounded, so this is the only bound there is.
FSMONITOR_COMMAND_SECONDS = 10


def fsmonitor_daemon(repo: Path, subcommand: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(['git', '-C', str(repo), 'fsmonitor--daemon', subcommand],
                          capture_output=True, text=True, timeout=FSMONITOR_COMMAND_SECONDS)


def stop_fsmonitor_daemons(*repos: Path) -> list[str]:
    # Problems are returned, not raised, so a test that is already failing can attach them to that failure
    # instead of having a cleanup error replace it.
    problems = []
    for repo in repos:
        # Never created, so nothing watches it; `git -C` would otherwise find an enclosing repository.
        if not (repo / '.git').is_dir():
            continue
        try:
            state = fsmonitor_daemon(repo, 'status')
            # `stop` exits 128 when no daemon runs, so only a watched repository is stopped.
            if state.returncode == 0:
                stopped = fsmonitor_daemon(repo, 'stop')
                if stopped.returncode:
                    problems.append(f'{repo}: stop exited {stopped.returncode}: {stopped.stderr.strip()}')
                    continue
                state = fsmonitor_daemon(repo, 'status')
        except subprocess.TimeoutExpired as expired:
            problems.append(f'{repo}: {" ".join(expired.cmd)} exceeded {expired.timeout}s')
            continue
        if state.returncode != 1:
            detail = f'{state.returncode} {state.stdout.strip()}{state.stderr.strip()}'
            problems.append(f'{repo}: not confirmed unwatched: {detail}')
    return problems


class FixtureRepositoryTests(unittest.TestCase):
    def test_fixture_repositories_are_created_only_by_commit_fixture(self):
        """A hand-rolled fixture reintroduces the #85 cleanup race, so the suite refuses to hold one."""
        problems = []
        for name, lines in sorted(hand_rolled_repository_sites().items()):
            reviewed, reason = HAND_ROLLED_EXEMPT.get(name, (0, 'no reviewed exemption'))
            if len(lines) != reviewed:
                problems.append(f'{name}: ' + ', '.join(map(str, lines))
                                + f' (reviewed {reviewed}: {reason})')
        if problems:
            self.fail(
                'hand-rolled fixture repository outside commit_fixture():\n  '
                + '\n  '.join(problems)
                + "\nA fixture that runs git init/add/commit itself reintroduces the race #85 removed: the"
                " commit's detached `git maintenance run --auto` is still writing .git when the test removes"
                " the directory, so cleanup fails with `ENOTEMPTY: '.git'`. Build the fixture with"
                ' commit_fixture() in script/test/release-operations.py, or review the site into'
                ' HAND_ROLLED_EXEMPT with a one-line reason.')

    def test_fixture_commit_leaves_no_background_maintenance(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory) / 'repo'; repo.mkdir()
            (repo / 'file').write_text('fixture\n')
            trace = Path(directory) / 'trace.json'
            with mock.patch.dict(os.environ, {'GIT_TRACE2_EVENT': str(trace)}):
                commit_fixture(repo)
                spawned = trace2_children.children(trace, 'maintenance', 'gc')
                self.assertEqual(spawned, [])  # Requires git >=2.30.
                # autoDetach=false (git >=2.47) keeps the control synchronous to avoid racing cleanup.
                subprocess.run(['git', '-C', str(repo), '-c', 'maintenance.auto=true', '-c', 'maintenance.autoDetach=false',
                                *FIXTURE_AUTHOR, 'commit', '--allow-empty', '-qm', 'control'], check=True, capture_output=True)
            self.assertTrue(trace2_children.children(trace, 'maintenance', 'gc'))

    def test_global_fsmonitor_starts_no_daemon_in_fixture(self):
        if not fsmonitor_daemon_builtin():
            # CI's git has the backend; failing there keeps this gate from going vacuous on a new runner image.
            if os.environ.get('GITHUB_ACTIONS') == 'true':
                self.fail('CI git lacks the builtin fsmonitor--daemon, so this test would be vacuous')
            self.skipTest('git has no builtin fsmonitor--daemon, so core.fsmonitor=true cannot spawn one')
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory) / 'repo'; repo.mkdir()
            (repo / 'file').write_text('fixture\n')
            control = Path(directory) / 'control'
            trace = Path(directory) / 'trace.json'
            config = Path(directory) / 'global.gitconfig'
            config.write_text('[core]\n\tfsmonitor = true\n')
            environment = {'GIT_TRACE2_EVENT': str(trace), 'GIT_CONFIG_GLOBAL': str(config), 'GIT_CONFIG_NOSYSTEM': '1'}
            with mock.patch.dict(os.environ, environment):
                # Daemons are stopped here, on both paths, while the directory still exists (#85): addCleanup
                # would run only after this `with` had already deleted it.
                try:
                    commit_fixture(repo)
                    # The release code's clean-source check is a later index read in the same fixture.
                    subprocess.run(['git', '-C', str(repo), 'status', '--porcelain'], check=True, capture_output=True)
                    self.assertEqual(trace2_children.children(trace, 'fsmonitor--daemon'), [])
                    # Unpinned, so only the hermetic global can start this daemon.
                    subprocess.run(['git', 'init', '-q', str(control)], check=True, capture_output=True)
                    try:
                        subprocess.run(['git', '-C', str(control), 'status', '--porcelain'],
                                       check=True, capture_output=True, timeout=10)
                    except subprocess.TimeoutExpired:
                        for problem in stop_fsmonitor_daemons(repo, control):
                            self.addCleanup(self.skipTest, f'fsmonitor cleanup: {problem}')
                        self.skipTest('git fsmonitor--daemon did not return on this host')
                except BaseException as failure:
                    for problem in stop_fsmonitor_daemons(repo, control):
                        failure.add_note(f'fsmonitor cleanup: {problem}')
                    raise
                self.assertEqual(stop_fsmonitor_daemons(repo, control), [])
            self.assertTrue(trace2_children.children(trace, 'fsmonitor--daemon'))


DOCKER_FAKE = """#!/usr/bin/env python3
import os, sys
with open(os.environ['LOG'], 'a') as f:
    f.write('docker\\t' + '\\t'.join(sys.argv[1:]) + '\\n')
sys.exit(0)
"""

SKOPEO_FAKE = """#!/usr/bin/env python3
import os, sys
argv = sys.argv[1:]
with open(os.environ['LOG'], 'a') as f:
    f.write('skopeo\\t' + '\\t'.join(argv) + '\\n')
if 'inspect' in argv and '--raw' in argv:
    sys.stdout.buffer.write(open(os.environ['FAKE_MANIFEST'], 'rb').read())
    sys.exit(0)
if 'copy' in argv:
    sys.exit(0)
sys.exit(99)
"""

CURL_FAKE = """#!/usr/bin/env python3
import json, os, sys
argv = sys.argv[1:]
with open(os.environ['LOG'], 'a') as f:
    f.write('curl\\t' + '\\t'.join(argv) + '\\n')
mapping = json.load(open(os.environ['FAKE_CURL_MAP']))

def value(flag):
    return argv[argv.index(flag) + 1] if flag in argv else None

def emit(url, output, header, configured):
    entry = mapping.get(url)
    if entry is None:
        sys.exit(3)
    if header:
        with open(header, 'w') as f:
            f.write('HTTP/1.1 %d\\r\\n' % entry['status'])
            for name, text in entry.get('headers', {}).items():
                f.write('%s: %s\\r\\n' % (name, text))
            f.write('\\r\\n')
    if output:
        with open(output, 'wb') as f:
            f.write(entry.get('body', '').encode())
    if not output:
        sys.stdout.write(entry.get('body', ''))
    if configured:
        sys.exit(0)
    sys.exit(22 if entry['status'] >= 400 else 0)

if '--config' in argv:
    url = None
    for line in open(value('--config')):
        line = line.strip()
        if line.startswith('url = '):
            url = line[len('url = '):].strip().strip('"')
    emit(url, value('--output'), value('--dump-header'), True)
else:
    emit(argv[-1], value('--output'), None, False)
"""


class FakeTools:
    def __init__(self, root: Path):
        self.root = root
        self.bin = root / 'bin'
        self.bin.mkdir()
        self.log = root / 'calls.log'
        self.log.write_text('')
        self.responses = root / 'responses.json'
        for name, body in (('docker', DOCKER_FAKE), ('skopeo', SKOPEO_FAKE), ('curl', CURL_FAKE)):
            path = self.bin / name
            for key, value in {'LOG': self.log, 'FAKE_CURL_MAP': self.responses}.items():
                body = body.replace("os.environ['" + key + "']", repr(str(value)))
            path.write_text(body)
            path.chmod(0o755)
        self.environ = {'PATH': str(self.bin) + os.pathsep + os.environ['PATH'], 'LOG': str(self.log),
                        'FAKE_CURL_MAP': str(self.responses),
                        'FAKE_MANIFEST': str(root / 'manifest.json')}

    def write_responses(self, mapping: dict) -> None:
        self.responses.write_text(json.dumps(mapping))

    def calls(self) -> list[list[str]]:
        return [line.split('\t') for line in self.log.read_text().splitlines() if line]


class SubprocessOperationTests(unittest.TestCase):
    """External tools are fake executables that log argv; no build is permitted."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.tools = FakeTools(self.root)
        self.layout = self.root / 'layout'
        self.graph = make_layout(self.layout, 'arm64')
        manifest = self.graph.manifest.blob(self.layout)
        (self.root / 'manifest.json').write_bytes(manifest.read_bytes())
        self.metadata = self.root / 'platform.json'
        self.metadata.write_text(json.dumps(inventory_json(self.graph, 'arm64')))
        self.authdir = self.root / 'docker-config'
        self.authdir.mkdir()
        (self.authdir / 'config.json').write_text('{"auths":{}}')
        self.env = dict(os.environ, **self.tools.environ, **{
            'GITHUB_REPOSITORY': REPO, 'GITHUB_REF': 'refs/heads/main',
            'GITHUB_SHA': 'a' * 40, 'GITHUB_RUN_ID': '264', 'GITHUB_RUN_ATTEMPT': '1',
            'GITHUB_ACTOR': 'fixture', 'GITHUB_TOKEN': 'fixture-token',
            'GHCR_PACKAGE_INVENTORY_TOKEN': 'fixture-inventory', 'DOCKER_CONFIG': str(self.authdir)})

    def absent(self) -> dict:
        return {'status': 404, 'headers': {},
                'body': json.dumps({'errors': [{'code': 'MANIFEST_UNKNOWN'}]})}

    def responses(self) -> dict:
        return {
            'https://api.github.com/repos/' + REPO: {'status': 200, 'body': json.dumps({'full_name': REPO})},
            'https://api.github.com/user': {'status': 200, 'headers': {'x-oauth-scopes': 'read:packages'},
                                            'body': json.dumps({'login': 'gregwebs'})},
            'https://api.github.com/users/gregwebs/packages?package_type=container&per_page=100':
                {'status': 200, 'headers': {}, 'body': '[]'},
            'https://api.github.com/users/gregwebs/packages/container/agent-vm-standard':
                {'status': 404, 'headers': {}, 'body': json.dumps({'message': 'Package not found.'})},
            'https://ghcr.io/token?service=ghcr.io&scope=repository:gregwebs/agent-vm-standard:pull,push':
                {'status': 200, 'headers': {}, 'body': json.dumps({'token': 'fixture'})},
            'https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0': self.absent(),
            'https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0-amd64': self.absent(),
            'https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0-arm64': self.absent()}

    def publish(self) -> subprocess.CompletedProcess:
        return subprocess.run(
            ['bash', str(ROOT / 'script/release/publish-standard.sh'), '--layout', str(self.layout),
             '--image', IMAGE, '--tag', 'v0.1.0-arm64', '--arch', 'arm64',
             '--metadata', str(self.metadata)],
            env=self.env, capture_output=True, text=True)

    def test_publish_platform_preserves_digests_and_never_builds(self):
        self.tools.write_responses(self.responses())
        result = self.publish()
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.tools.calls()
        self.assertFalse([c for c in calls if c[0] == 'docker'], calls)
        self.assertNotIn('build', ' '.join(sum(calls, [])))
        copies = [c for c in calls if c[0] == 'skopeo' and 'copy' in c]
        self.assertEqual(len(copies), 1)
        self.assertIn('--preserve-digests', copies[0])
        self.assertIn('docker://' + IMAGE + ':v0.1.0-arm64', copies[0])
        self.assertEqual(copies[0][copies[0].index('--authfile') + 1],
                         str(Path(self.authdir, 'config.json').resolve()))
        self.assertEqual(len([c for c in calls if c[0] == 'skopeo' and 'inspect' in c and '--raw' in c]), 2)

    def test_publish_platform_refuses_occupied_ref(self):
        mapping = self.responses()
        body = (self.root / 'manifest.json').read_text()
        mapping['https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0'] = {
            'status': 200, 'headers': {'docker-content-digest': 'sha256:' + hashlib.sha256(body.encode()).hexdigest()},
            'body': body}
        self.tools.write_responses(mapping)
        result = self.publish()
        self.assertEqual(result.returncode, 1)
        self.assertFalse([c for c in self.tools.calls() if c[0] == 'skopeo' and 'copy' in c])

    def test_public_download_exact_url_and_missing_asset_fail(self):
        assets = self.root / 'assets'
        assets.mkdir()
        version, archive = '0.1.0', 'agent-vm-standard-v0.1.0-linux-arm64.oci.tar'
        url = SOURCE + '/releases/download/v' + version + '/' + archive
        self.tools.write_responses({url: {'status': 200, 'headers': {}, 'body': 'archive-bytes'}})
        env = dict(os.environ, **self.tools.environ)
        binary = fixture_release_binary()
        result = subprocess.run([binary, 'public-download', '--name', archive, '--version', version,
                                 '--out', str(assets)], env=env, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((assets / archive).read_text(), 'archive-bytes')
        self.assertEqual([c[-1] for c in self.tools.calls() if c[0] == 'curl'][-1], url)
        self.tools.write_responses({})
        missing = 'agent-vm-standard-v0.1.0-linux-arm64.spdx.json'
        result = subprocess.run([binary, 'public-download', '--name', missing, '--version', version,
                                 '--out', str(assets)], env=env, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1)
        attempted = [c[-1] for c in self.tools.calls() if c[0] == 'curl']
        self.assertEqual(attempted[-1], SOURCE + '/releases/download/v' + version + '/' + missing)
        self.assertEqual(len(set(attempted)), len(attempted))


class ReviewRegressionTests(unittest.TestCase):
    def test_clean_committed_entrypoint_needs_no_bytecode_environment(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            shutil.copytree(ROOT / 'script/release', root / 'script/release', ignore=shutil.ignore_patterns('__pycache__'))
            (root / 'images/standard').mkdir(parents=True)
            (root / 'images/standard/version').write_text('0.1.0\n')
            install_fixture_binary(root)
            sha = commit_fixture(root)
            binary = Path(directory).parent / (root.name + '-bin'); binary.mkdir()
            docker = binary / 'docker'
            docker.write_text('#!/bin/sh\necho clean-source-gate-passed >&2\nexit 17\n')
            docker.chmod(0o755)
            env = dict(os.environ, PATH=str(binary) + ':' + os.environ['PATH'], GITHUB_REPOSITORY=REPO,
                       GITHUB_REF='refs/heads/main', GITHUB_SHA=sha, GITHUB_RUN_ID='264', GITHUB_RUN_ATTEMPT='1')
            env.pop('PYTHONDONTWRITEBYTECODE', None)
            release_bin = str(root / 'target/avm-release-bin/avm-release')
            for arguments in (['--help'], ['check-evidence', '--help'],
                ['check-evidence', '--release', str(root / 'missing.json'), '--evidence-dir', str(root)]):
                direct = subprocess.run([release_bin, 'content', *arguments],
                                        env=env, capture_output=True, text=True)
                self.assertIn(direct.returncode, (0, 1))
                self.assertNotIn('Traceback', direct.stderr)
                self.assertEqual(subprocess.check_output(['git', 'status', '--porcelain'], cwd=root), b'')
                self.assertFalse(list(root.rglob('__pycache__')))
            result = subprocess.run(['bash', str(root / 'script/release/build-standard.sh'), '--arch',
                'arm64' if platform.machine() in ('arm64', 'aarch64') else 'amd64', '--version', '0.1.0',
                '--out', str(Path(directory).parent / (root.name + '-output')),
                '--scratch-root', str(Path(directory).parent / (root.name + '-scratch'))],
                env=env, capture_output=True, text=True)
            # The deliberate Docker failure occurs after source validation.
            self.assertNotIn('release requires clean committed sources', result.stderr)
            self.assertIn('docker', result.stderr)
            self.assertEqual(subprocess.check_output(['git', 'status', '--porcelain'], cwd=root), b'')
            self.assertFalse(list(root.rglob('__pycache__')))
            for suffix in ('-output', '-scratch', '-bin'):
                shutil.rmtree(Path(directory).parent / (root.name + suffix), ignore_errors=True)

    def test_preflight_sigterm_auth_scratch_is_outside_artifact_root(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            artifact = root / 'artifact'
            marker = root / 'private-path'
            binary_dir = root / 'bin'
            binary_dir.mkdir()
            curl = binary_dir / 'curl'
            curl.write_text('#!/usr/bin/env python3\n'
                            'import sys, time\n'
                            'from pathlib import Path\n'
                            'argv = sys.argv[1:]\n'
                            'if "--config" in argv:\n'
                            '    config = Path(argv[argv.index("--config") + 1])\n'
                            f'    Path({str(marker)!r}).write_text(str(config.parent))\n'
                            '    time.sleep(60)\n'
                            'sys.exit(0)\n')
            curl.chmod(0o755)
            env = dict(os.environ, PATH=str(binary_dir) + ':' + os.environ['PATH'],
                       GITHUB_REPOSITORY=REPO, GITHUB_REF='refs/heads/main',
                       GITHUB_SHA='a' * 40, GITHUB_RUN_ID='264', GITHUB_RUN_ATTEMPT='1',
                       GITHUB_TOKEN='synthetic-secret', GHCR_PACKAGE_INVENTORY_TOKEN='synthetic-secret',
                       GITHUB_ACTOR='fixture')
            import time
            proc = subprocess.Popen([fixture_release_binary(), 'preflight', '--version', '0.1.0',
                                     '--source-sha', 'a' * 40, '--run-id', '264', '--run-attempt', '1',
                                     '--out', str(artifact)], env=env, start_new_session=True)
            try:
                for _ in range(200):
                    if marker.exists():
                        break
                    time.sleep(0.02)
                self.assertTrue(marker.exists())
                os.killpg(proc.pid, signal.SIGTERM)
                proc.wait(timeout=10)
                private = Path(marker.read_text())
                self.assertFalse(private.is_relative_to(artifact))
                self.assertFalse(list(artifact.rglob('*')))
                self.assertIn('synthetic-secret', (private / '1.curl').read_text())
                shutil.rmtree(private)
            finally:
                if proc.poll() is None:
                    proc.kill(); proc.wait()

    def test_verify_shell_signature_failure_has_no_build_or_success_record(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory); binary = root / 'bin'; binary.mkdir()
            log = root / 'calls.log'
            for name in ('gh', 'docker', 'skopeo', 'msb'):
                tool = binary / name
                tool.write_text('#!/bin/sh\nprintf "%s\\n" "' + name + ' $*" >> ' + str(log) + '\nexit 17\n')
                tool.chmod(0o755)
            (root / 'release.json').write_text('{}')
            arch = 'arm64' if platform.machine() in ('arm64', 'aarch64') else 'amd64'
            result = subprocess.run(['bash', str(ROOT / 'script/release/verify-release.sh'), '--version', '0.1.0',
                '--arch', arch, '--assets-dir', str(root), '--msb-bin', str(binary / 'msb'), '--boot'],
                env=dict(os.environ, PATH=str(binary)+':'+os.environ['PATH']), capture_output=True)
            self.assertEqual(result.returncode, 1)
            self.assertNotIn('build', log.read_text())
            self.assertTrue(log.read_text().startswith('gh attestation verify'))
            self.assertFalse(list(root.rglob('verification-*.json')))
            self.assertFalse(list(root.rglob('public-assets')))


class ReleaseInterfaceTests(unittest.TestCase):
    """Real public wrappers/policies, fake external clients; never deployment proof."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.checkout = self.root / 'checkout'
        self.checkout.mkdir()
        for name in ('script', 'images'):
            shutil.copytree(ROOT / name, self.checkout / name, ignore=shutil.ignore_patterns('__pycache__'))
        # The release fixtures below are written for 0.1.0 and committed_version()
        # reads this copied file, so pin it instead of tracking the repository bump.
        (self.checkout / 'images/standard/version').write_text('0.1.0\n')
        install_fixture_binary(self.checkout)
        self.sha = commit_fixture(self.checkout)
        self.release_bin = str(self.checkout / 'target/avm-release-bin/avm-release')
        self.arch = {'arm64': 'arm64', 'aarch64': 'arm64', 'x86_64': 'amd64'}[platform.machine()]
        self.assets = self.root / 'assets'; self.assets.mkdir()
        self.binary = self.root / 'bin'; self.binary.mkdir()
        self.remote = self.root / 'remote'; self.remote.mkdir()
        self.calls_path = self.root / 'calls.jsonl'
        self.config_path = self.root / 'config.json'
        source = (ROOT / 'script/test/fixtures/release_fake_cli.py').read_text()
        source = source.replace('#!/usr/bin/env python3', '#!' + sys.executable).replace('__FIXTURE_CONFIG__', str(self.config_path))
        for name in ('docker', 'buildx', 'skopeo', 'gh', 'curl', 'msb', 'bash', 'htpasswd', 'otool', 'ldd'):
            tool = self.binary / name; tool.write_text(source); tool.chmod(0o755)
        self.firmware = self.root / 'firmware'; self.firmware.write_bytes(b'fake firmware; not a real runtime')
        inventories, layouts, folders = [], {}, []
        for arch in ('amd64', 'arm64'):
            folder = self.root / arch; folder.mkdir(); folders.append(folder)
            layout = folder / 'layout'; graph = make_layout(layout, arch); layouts[arch] = str(layout)
            archive = self.assets / f'agent-vm-standard-v0.1.0-linux-{arch}.oci.tar'
            with tarfile.open(archive, 'w') as tar:
                for name in ('oci-layout', 'index.json', 'blobs'): tar.add(layout / name, arcname=name)
            sbom = self.assets / f'agent-vm-standard-v0.1.0-linux-{arch}.spdx.json'
            sbom.write_text('{"spdxVersion":"SPDX-2.3","packages":[{"name":"standard"}]}')
            inventory_data = inventory_json(graph, arch)
            inventory_data.update(source_sha=self.sha,
                                  selections={name: value for name, value in selections().items()},
                                  archive=asset(archive).json(), sbom=asset(sbom).json())
            inventory = PlatformInventory(inventory_data)
            inventories.append(inventory)
            metadata = self.assets / f'platform-{arch}.json'; atomic_json(metadata, inventory.json())
            self.bundle(f'platform-{arch}-files.sigstore.json', [metadata, archive, sbom])
            self.bundle(f'platform-{arch}-image.sigstore.json', [graph.manifest.digest])
            self.bundle(f'platform-{arch}-sbom.sigstore.json', [graph.manifest.digest], json.loads(sbom.read_text()))
            for path in (metadata, archive, sbom, *self.assets.glob(f'platform-{arch}-*.sigstore.json')):
                shutil.copyfile(path, folder / ('platform.json' if path == metadata else path.name))
        self.folders = folders
        self.index = self.root / 'index.json'
        atomic_json(self.index, {'schemaVersion': 2, 'mediaType': INDEX,
            'manifests': [dict(mediaType=x.graph.manifest.media_type, size=x.graph.manifest.size, digest=x.graph.manifest.digest.value, platform={'os': 'linux', 'architecture': x.graph.arch}) for x in inventories]})
        self.release = ReleaseMetadata(parse_version('0.1.0'), self.sha, '264', '1',
            hash_file(self.index)[0], tuple(inventories))
        atomic_json(self.assets / 'release.json', self.release.json())
        checksums(self.assets, ['release.json'] + [x.name for i in inventories for x in (i.archive, i.sbom)])
        self.bundle('release-metadata.sigstore.json', [self.assets / 'release.json', self.assets / 'SHA256SUMS'])
        self.bundle('release-index.sigstore.json', [self.release.index_digest])
        atomic_json(self.assets / 'state.json', {'release_id': 264, 'version': '0.1.0', 'source_sha': self.sha,
            'release_subject': hash_file(self.assets / 'release.json')[0].value,
            'index_digest': self.release.index_digest.value, 'files': ['release.json', 'SHA256SUMS']})
        self.config = {'state': str(self.remote), 'calls': str(self.calls_path), 'bin': str(self.binary),
            'arch': self.arch, 'source_sha': self.sha, 'layouts': layouts, 'index': str(self.index),
            'index_digest': self.release.index_digest.value, 'assets': str(self.assets)}
        self.env = dict(os.environ, PATH=str(self.binary) + ':' + os.environ['PATH'], PYTHONDONTWRITEBYTECODE='1',
            GITHUB_REPOSITORY=REPO, GITHUB_REF='refs/heads/main', GITHUB_SHA=self.sha,
            GITHUB_RUN_ID='264', GITHUB_RUN_ATTEMPT='1', GITHUB_TOKEN='fixture-host-secret',
            GITHUB_ACTOR='fixture', GITHUB_ACTIONS='true',
            GH_TOKEN='fixture-host-secret', GHCR_PACKAGE_INVENTORY_TOKEN='fixture-owner-secret',
            MSB_LIBKRUNFW_PATH=str(self.firmware), MSB_LIBKRUN_VERSION='fake-runtime', MSB_LIBKRUN_EMBEDDED='1')
        # The real Darwin storage gate still sees an existing backing filesystem.
        self.env['RELEASE_VM_BACKING_PATH'] = str(self.root)
        auth = self.root / 'publisher-auth'; auth.mkdir()
        (auth / 'config.json').write_text('{"auths":{}}')
        self.env['DOCKER_CONFIG'] = str(auth)
        self.owned_states = set()
        self.addCleanup(self.remove_owned_states)

    def bundle(self, name, subjects, spdx=None):
        invocation = SOURCE + '/actions/runs/264/attempts/1'
        entries = []
        for subject in subjects:
            digest = subject if isinstance(subject, Sha) else hash_file(subject)[0]
            entries.append({'verificationResult': {'verifiedTimestamps': [], 'statement': {
                'subject': [{'digest': {'sha256': digest.value[7:]}}],
                'predicateType': spdx_predicate_type(spdx) if spdx is not None else SLSA,
                'predicate': spdx if spdx is not None else {'runDetails': {'metadata': {'invocationId': invocation}}}},
                'signature': {'certificate': {'runInvocationURI': invocation}}}})
        atomic_json(self.assets / name, {'fake_verified': entries})

    def calls(self):
        return [json.loads(x) for x in self.calls_path.read_text().splitlines()] if self.calls_path.exists() else []

    def remember_owned_states(self):
        # Cumulative ledger: some tests reset self.calls_path, so reading only the
        # current calls file at cleanup would forget earlier owned states.
        for call in self.calls():
            home = call['env'].get('MSB_HOME')
            if not home:
                continue
            parent = Path(home).parent
            if parent.parent == Path('/tmp') and parent.name.startswith(('av264-', 'a264-')):
                self.owned_states.add(parent)

    def remove_owned_states(self):
        for parent in self.owned_states:
            shutil.rmtree(parent, ignore_errors=True)

    def invoke(self, mode, failure=None, env=None):
        self.config.update(mode=mode, failure=failure)
        atomic_json(self.config_path, self.config)
        if mode == 'verify':
            script, args = 'verify-release.sh', ['--version', '0.1.0', '--arch', self.arch, '--assets-dir', str(self.assets),
                '--msb-bin', str(self.binary / 'msb'), '--boot']
        elif mode == 'prepare':
            script, args = 'release-standard.sh', ['prepare', '--version', '0.1.0', '--source-sha', self.sha,
                '--run-id', '264', '--run-attempt', '1', '--platform-dir', str(self.folders[0]),
                '--platform-dir', str(self.folders[1]), '--out', str(self.root / 'assembled')]
        else:
            script, args = 'release-standard.sh', ['publish', '--state', str(self.assets / 'state.json')]
        result = subprocess.run(['/bin/bash', str(self.checkout / 'script/release' / script), *args],
            env=env or self.env, capture_output=True, text=True, timeout=180)
        self.remember_owned_states()
        return result

    def test_successful_verifier_interface_is_isolated_build_free_and_hash_bound(self):
        result = self.invoke('verify')
        self.assertEqual(result.returncode, 0, result.stderr)
        records = list(self.assets.rglob('verification-' + self.arch + '.json'))
        self.assertEqual(len(records), 1)
        record = read_json(records[0])
        self.assertEqual(set(record['checks']), {
            'metadata-signature', 'platform-signatures', 'public-assets', 'anonymous-index',
            'anonymous-platform', 'registry-archive-graph', 'docker-artifact',
            'msb-registry-inspect', 'msb-archive-inspect', 'msb-registry-boot', 'msb-archive-boot',
            'corrupt-archive', 'missing-asset', 'wrong-architecture', 'fixture-corrupt-blob',
            'fixture-corrupt-archive', 'fixture-wrong-architecture', 'runtime-doctor',
        })
        self.assertEqual(record['release_subject'], hash_file(self.assets / 'release.json')[0].value)
        self.assertEqual(record['platform'], self.release.platform(self.arch).json())
        self.assertEqual(record['index_digest'], self.release.index_digest.value)
        registry = read_json(records[0].parent / (self.arch + '-registry-state.log'))
        archive = read_json(records[0].parent / (self.arch + '-archive-state.log'))
        self.assertNotEqual(registry['MSB_HOME'], archive['MSB_HOME'])
        self.assertEqual(registry['initial_cache_entries'], [])
        self.assertFalse(registry['docker_on_path'])
        names = {x['name'] for x in record['logs']}
        self.assertGreater(len(names), 50)
        for log in record['logs']:
            data = (records[0].parent / log['name']).read_bytes()
            self.assertEqual(len(data), log['size'])
            self.assertEqual('sha256:' + hashlib.sha256(data).hexdigest(), log['sha256'])
        for check in record['checks'].values():
            self.assertEqual(check['status'], 0)
            self.assertTrue(check['logs']); self.assertTrue(set(check['logs']) <= names)
        calls = self.calls()
        self.assertFalse(any(arg in ('build', 'prune') for x in calls for arg in x['argv']))
        self.assertTrue(any(x['tool'] == 'bash' and '--artifact' in x['argv'] for x in calls))
        self.assertTrue(any(x['tool'] == 'docker' and x['argv'][0] == 'pull' for x in calls))
        self.assertTrue(any(x['tool'] == 'curl' and '/releases/download/' in x['argv'][-1] for x in calls))
        states = {x['env']['MSB_HOME'] for x in calls if x['env'].get('MSB_HOME')}
        self.assertGreaterEqual(len(states), 10)
        for call in calls:
            if call['env'].get('MSB_HOME'):
                self.assertFalse(call['credential_variables'])
                if Path(call['env']['MSB_HOME']).parent.name.startswith('av264-'):
                    self.assertIsNone(call['env']['DOCKER_CONFIG'])
                    self.assertIsNone(call['env']['DOCKER_HOST'])
                    self.assertNotIn(str(self.binary), call['env']['PATH'])
                else:
                    self.assertEqual(read_json(Path(call['env']['DOCKER_CONFIG']) / 'config.json')['auths'], {})
            if call['tool'] == 'curl':
                self.assertFalse(call['credential_variables'])
                if '/releases/download/' in call['argv'][-1]:
                    self.assertEqual(call['env']['HOME'], '/nonexistent')
                    self.assertEqual(call['argv'][:3], ['-q', '--netrc-file', '/dev/null'])
            if call['tool'] == 'skopeo' or (call['tool'] == 'docker' and call['argv'][0] == 'pull'):
                self.assertFalse(call['credential_variables'])
                auth = read_json(Path(call['env']['DOCKER_CONFIG']) / 'config.json')
                self.assertEqual(auth['auths'], {})
        self.assertFalse(subprocess.check_output(['git', '-C', str(self.checkout), 'status', '--porcelain']).strip())

    def test_verifier_late_failures_never_emit_success(self):
        for failure, expected in (('signature', 'invocation'), ('import', 'av264-standard:archive'), ('evidence-write', 'verification-')):
            with self.subTest(failure=failure):
                self.calls_path.unlink(missing_ok=True)
                (self.remote / 'remote.json').unlink(missing_ok=True)
                result = self.invoke('verify', failure)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn(expected, result.stderr)
                self.assertFalse([x for x in self.assets.rglob('verification-*.json') if x.is_file()])
                calls = self.calls()
                self.assertFalse(any('build' in x['argv'] for x in calls))
                self.assertNotIn('Traceback', result.stderr)
                self.assertNotIn('completed verification-', result.stdout)
                if failure == 'signature':
                    self.assertTrue(any(x['tool'] == 'msb' and x['argv'][0] == 'create' for x in calls))
                    self.assertFalse(any(x['tool'] == 'docker' and x['argv'][0] == 'pull' for x in calls))
                elif failure == 'import':
                    self.assertTrue(any(x['tool'] == 'docker' and x['argv'][0] == 'pull' for x in calls))
                    self.assertTrue(any(x['tool'] == 'msb' and 'av264-standard:archive' in x['argv'] for x in calls))
                else:
                    remote = read_json(self.remote / 'remote.json')
                    self.assertEqual(remote['removes'], 7)
                    self.assertTrue((Path(remote['verify_root']) / ('verification-' + self.arch + '.json')).is_dir())

    def test_publish_rejects_same_source_foreign_run_or_attempt_before_any_client(self):
        for run, attempt in (('265', '1'), ('264', '2')):
            with self.subTest(run=run, attempt=attempt):
                result = self.invoke('publish', env=dict(self.env, GITHUB_RUN_ID=run, GITHUB_RUN_ATTEMPT=attempt))
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('another run/attempt', result.stderr)
                self.assertEqual(self.calls(), [])

    def test_publish_signature_upload_and_index_controls_stop_publication(self):
        for failure in ('publish-signature', 'upload', 'index-changed', 'platform-tag-changed', 'platform-tag-deleted', None):
            with self.subTest(failure=failure):
                self.calls_path.unlink(missing_ok=True)
                (self.remote / 'remote.json').unlink(missing_ok=True)
                result = self.invoke('publish', failure)
                self.assertEqual(result.returncode, int(failure is not None), result.stderr)
                calls = self.calls()
                self.assertEqual(any(x['argv'][:2] == ['release', 'edit'] for x in calls), failure is None)
                if failure == 'publish-signature':
                    self.assertIn('invocation/SPDX mismatch', result.stderr)
                    self.assertFalse(any(x['argv'][:2] == ['release', 'upload'] for x in calls))
                elif failure == 'upload':
                    self.assertTrue(any(x['argv'][:2] == ['release', 'upload'] for x in calls))
                elif failure is None:
                    remote = read_json(self.remote / 'remote.json')
                    state = read_json(self.assets / 'state.json')
                    self.assertTrue(remote['published'])
                    self.assertEqual(len(remote['uploads']), len(state['files']))
                self.assertFalse(any('build' in x['argv'] for x in calls))

    def test_prepare_failures_stop_continuation_and_success_signs_and_publishes(self):
        for failure in ('index', 'draft'):
            with self.subTest(failure=failure):
                shutil.rmtree(self.root / 'assembled', ignore_errors=True)
                (self.remote / 'remote.json').unlink(missing_ok=True)
                self.calls_path.unlink(missing_ok=True)
                result = self.invoke('prepare', failure)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('imagetools' if failure == 'index' else 'POST', result.stderr)
                self.assertFalse((self.root / 'assembled/state.json').exists())
                self.assertFalse((self.root / 'assembled/result.json').exists())
                calls = self.calls()
                self.assertFalse(any(x['argv'][:2] == ['release', 'upload'] for x in calls))
                if failure == 'index':
                    self.assertFalse(any('--method' in x['argv'] for x in calls))
                else:
                    self.assertTrue(any(x['tool'] == 'docker' and 'imagetools' in x['argv'] for x in calls))
        shutil.rmtree(self.root / 'assembled', ignore_errors=True)
        self.calls_path.unlink(missing_ok=True)
        (self.remote / 'remote.json').unlink(missing_ok=True)
        result = self.invoke('prepare')
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        assembled = self.root / 'assembled'
        self.bundle('release-metadata.sigstore.json', [assembled / 'release.json', assembled / 'SHA256SUMS'])
        self.bundle('release-index.sigstore.json', [self.release.index_digest])
        for name in ('release-metadata.sigstore.json', 'release-index.sigstore.json'):
            shutil.copyfile(self.assets / name, assembled / name)
        self.config.update(mode='publish', failure=None)
        atomic_json(self.config_path, self.config)
        result = subprocess.run(['/bin/bash', str(self.checkout / 'script/release/release-standard.sh'),
            'publish', '--state', str(assembled / 'state.json')], env=self.env,
            capture_output=True, text=True, timeout=180)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        remote = read_json(self.remote / 'remote.json')
        self.assertTrue(remote['published'])
        self.assertEqual(len(remote['uploads']), len(read_json(assembled / 'state.json')['files']))
        calls = self.calls()
        self.assertFalse(any('build' in x['argv'] for x in calls))
        self.assertEqual(sum(x['tool'] == 'gh' and '--method' in x['argv'] for x in calls), 1)
        for arch in ('amd64', 'arm64'):
            self.assertTrue(any(x['tool'] == 'skopeo' and x['argv'][-1].endswith(':v0.1.0-' + arch) for x in calls))

    def test_platform_tag_replacement_and_deletion_block_final_verifier(self):
        for failure in ('platform-tag-changed', 'platform-tag-deleted'):
            with self.subTest(failure=failure):
                self.calls_path.unlink(missing_ok=True)
                (self.remote / 'remote.json').unlink(missing_ok=True)
                result = self.invoke('verify', failure)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertFalse([x for x in self.assets.rglob('verification-*.json') if x.is_file()])
                self.assertTrue(any(x['tool'] == 'skopeo' and x['argv'][-1].endswith(':v0.1.0-' + self.arch)
                                    for x in self.calls()))

    def test_nested_docker_json_and_missing_buildx_are_classified(self):
        for context in ([], [None], [{}], [{'Endpoints': []}], [{'Endpoints': {'docker': []}}],
                        [{'Endpoints': {'docker': {'Host': []}}}]):
            with self.subTest(context=context):
                self.config['context'] = context
                atomic_json(self.config_path, self.config)
                for argv, prefix in (
                    ([self.release_bin, 'storage', '--scratch', str(self.root), '--output', str(self.root / 'storage.json')], 'storage:'),
                    ([self.release_bin, 'transports', '--arch', self.arch, '--scratch-root', str(self.root)], 'transport:'),
                ):
                    result = subprocess.run(argv,
                        env=self.env, capture_output=True, text=True, timeout=30)
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn(prefix, result.stderr)
                    self.assertIn('Docker context', result.stderr)
                    self.assertNotIn('Traceback', result.stderr)
                result = self.invoke('verify')
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('verify-release: Docker context', result.stderr)
                self.assertNotIn('Traceback', result.stderr)
        self.config.pop('context')
        self.config['plugins'] = [{'Name': 'unrelated', 'Path': str(self.binary / 'docker')}]
        result = self.invoke('verify')
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn('exactly one named buildx plugin required', result.stderr)
        self.assertNotIn('Traceback', result.stderr)
        self.config['plugins'] = []
        result = self.invoke('verify')
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn('exactly one named buildx plugin required', result.stderr)
        self.assertNotIn('Traceback', result.stderr)
        self.config.pop('plugins')
        for daemon in ({'DriverStatus': {}}, {'DriverStatus': [None]},
                       {'DriverStatus': [['driver-type', 'io.containerd.snapshotter.v1']], 'ID': [], 'DockerRootDir': '/fake'},
                       {'DriverStatus': [['driver-type', 'io.containerd.snapshotter.v1']], 'ID': 'fake',
                        'DockerRootDir': '/fake', 'Containerd': []}):
            with self.subTest(daemon=daemon):
                self.config['daemon'] = daemon
                atomic_json(self.config_path, self.config)
                result = subprocess.run([self.release_bin, 'storage',
                    '--scratch', str(self.root), '--output', str(self.root / 'storage.json')],
                    env=self.env, capture_output=True, text=True, timeout=30)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('storage: daemon', result.stderr)
                self.assertNotIn('Traceback', result.stderr)

    def test_changed_recorded_draft_stops_before_signing_or_upload(self):
        for change in ({'draft': False}, {'assets': [{'id': 1}]}, {'target_commitish': 'b' * 40}, {'tag_name': 'v0.2.0'}):
            with self.subTest(change=change):
                self.calls_path.unlink(missing_ok=True)
                atomic_json(self.remote / 'remote.json', {'draft': dict(id=264, draft=True, assets=[],
                    target_commitish=self.sha, tag_name='v0.1.0') | change})
                result = self.invoke('publish')
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('recorded draft changed', result.stderr)
                self.assertEqual(len(self.calls()), 1)




if __name__ == '__main__':
    unittest.main()
