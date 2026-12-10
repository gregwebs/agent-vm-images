#!/usr/bin/env python3
"""The one builder of a gopls writer's repository tree, its environment and its observations.

Two suites drive a writer against a temporary checkout: ``gopls-closure-maintenance.py``
(the writer's own fault table, now ``avm-pin gopls-upgrade`` through
``script/dev/upgrade-gopls.sh``) and ``gopls-writer-parity.py`` (the differential over both
writers until #254). They need the same five things, and a second copy of any of them would
be a second answer to one question:

* **the tree.** :func:`repository` builds a checkout from named sources, so the parity
  suite can build both sides' trees from the *same* committed bytes and differ only in the
  declared writer files (self-control SC-6 compares exactly that).
* **the writers' programs.** A tree carries the launcher and ``script/build/avm-pin.sh``;
  the Go writer itself is the fixture ``avm-pin`` a suite puts first on PATH, because a tree
  without ``cmd/avm-pin`` takes the binary its PATH names. The parity suite's oracle side
  instead needs the ``python3`` launcher that runs the frozen shell writer's stager.
* **the environment.** One definition of the writer child's PATH and of the one loopback
  origin both engines read, so the executables the boundary allowlists and the ones the
  writer resolves cannot drift apart.
* **the signal channel.** A suite inside the OS boundary cannot signal a writer that is
  also inside it on every platform, so an outside supervisor does it. The request and
  result are single-line documents whose *reader* owns the atomicity (#248).
* **observations.** What a run wrote, with kind, mode and digest, so "a restored file" and
  "a file that happened to have the same bytes" are told apart.

Nothing here decides anything about a writer: every rule stays in the suite that names it.
This module survives #254 because the maintenance suite keeps using it.
"""
from __future__ import annotations

import errno
import hashlib
import json
import os
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Sequence

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
REPOSITORY_ROOT = HERE.parents[3]
sys.path.append(str(HERE.parent / 'rust-toolchain'))

from executables import go_executables  # noqa: E402
from scratch import remove_tree  # noqa: E402

# The writer's own paths, relative to a tree root. The first is the launcher `avm-pin
# gopls-upgrade` is handed by; the second and third are the shell writer and the two Python
# modules the parity suite's oracle copy runs, kept under ``oracle/`` so the step-8 cutover
# could not change what the differential compares.
WRITER = 'script/dev/upgrade-gopls.sh'
STAGER = 'script/dev/gopls-closure-update.py'
MODEL = 'examples/layers/go-dev/gopls_closure.py'
PUBLISHER = 'script/build/transactional-publish.sh'
DOCKERFILE = 'examples/layers/go-dev/Dockerfile'
DATA = 'examples/layers/go-dev/data/gopls-closure'
# The Go writer's entry point. A tree without ``cmd/avm-pin`` takes the binary its PATH
# names, which is how a fixture build is driven without building inside the tree.
AVM_PIN_SH = 'script/build/avm-pin.sh'
ORACLE = HERE / 'oracle'

# What the Go writer's launcher path starts: this shell, and nothing else. The writer is a
# binary, so it resolves no host tool (`avm-pin.sh` uses bash builtins and `command -v`,
# and a tree without ``cmd/avm-pin`` takes the binary its PATH names). A missing entry is a
# hard failure in the first case, not a silent widening.
WRITER_TOOLS = ('bash',)
# Everything the *oracle*'s shell children start. The parity suite's boundary covers both
# engines until #254, so it asks for this tuple and the one above; python3 and mktemp come
# from the ``python3`` launcher directory that suite installs, never from here.
ORACLE_WRITER_TOOLS = ('bash', 'sh', 'cp', 'mv', 'rm', 'rmdir', 'mkdir', 'mktemp', 'cat',
                       'cmp', 'sha256sum', 'grep', 'sed', 'head', 'tail', 'dirname',
                       'basename', 'env', 'sleep', 'true', 'uname', 'chmod', 'stat')
SYSTEM_SHELLS = ('/bin/bash', '/usr/bin/bash', '/bin/sh', '/usr/bin/sh', '/usr/bin/env')
# The tail of the writer child's PATH: the base system, and deliberately nothing from the
# suite's own PATH. A homebrew ``gnubin`` entry first there names a different build of the
# same tool than the writer starts.
BASE_WRITER_PATH = ('/usr/local/bin', '/usr/bin', '/bin', '/usr/sbin', '/sbin')

SIGNAL_REQUEST = 'signal-request'
SIGNAL_RESULT = 'signal-result'
# The liveness channel. The suite runs inside the OS boundary, where `ps` is an
# unregistered executable the audit hook refuses; the supervisor runs outside it and can
# answer. One request at a time, the same way the signal channel works.
PROBE_REQUEST = 'probe-request'
PROBE_RESULT = 'probe-result'
CHANNEL_BOUND = 30.0
CHANNEL_POLL = 0.005
MALFORMED_REQUEST = 'refused: malformed request'
# No process can hold this pid (Linux caps ``pid_max`` at 2**22).
UNREACHABLE_PID = 4194305


# --- the tree ---------------------------------------------------------------

def oracle_sources() -> dict[str, Path]:
    """The writer files a tree takes from the frozen oracle copy."""
    return {WRITER: ORACLE / 'upgrade-gopls.sh',
            STAGER: ORACLE / 'gopls-closure-update.py',
            MODEL: ORACLE / 'gopls_closure.py'}


def live_sources() -> dict[str, Path]:
    """The one writer file a tree takes from this checkout: the launcher.

    The policy is compiled into the fixture ``avm-pin`` the suite puts first on PATH, so
    the checkout contributes no stager and no model file to the tree any more.
    """
    return {WRITER: REPOSITORY_ROOT / WRITER}


def dockerfile_text(go_version: str, gopls_version: str = 'v0.0.1') -> str:
    """The fixture Dockerfile: the two slots the writer asserts and nothing to build."""
    return f'ARG GO_VERSION={go_version}\nFROM fixture\nARG GOPLS_VERSION={gopls_version}\n'


def repository(root: Path, *, sources: dict[str, Path] | None = None,
               go_version: str, gopls_version: str = 'v0.0.1') -> Path:
    """One checkout a writer can run against.

    ``sources`` names the writer files this side carries (oracle copy or live bytes); every
    other file is the same committed file on both sides. The Dockerfile is generated rather
    than copied because the fixture closure's release is synthetic: its two slots are what
    the writer asserts, and its body is never built (plan §4.4).
    """
    root = Path(root)
    # The checkout scaffolding both engines read: the shell engine the oracle still
    # sources, and the locator the launcher resolves its writer through.
    for relative in (PUBLISHER, AVM_PIN_SH):
        destination = root / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPOSITORY_ROOT / relative, destination)
    for relative, origin in (sources if sources is not None else live_sources()).items():
        destination = root / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(origin, destination)
    (root / DOCKERFILE).parent.mkdir(parents=True, exist_ok=True)
    (root / DOCKERFILE).write_text(dockerfile_text(go_version, gopls_version))
    return root


def pinned_data(data: Path, *, dockerfile_source: Path) -> Path:
    """Copy a committed closure directory into a tree, for a case that starts from it."""
    destination = Path(data)
    if destination.exists():
        return destination
    shutil.copytree(dockerfile_source, destination)
    return destination


def build_fixture_writer(go_root: Path) -> Path:
    """The `example_fixture` build of `avm-pin`, from the one builder that makes it.

    Built outside the OS boundary and outside any writer tree: a tree without
    `cmd/avm-pin` resolves the binary its PATH names, which is how every suite hands a
    writer to a synthetic closure. The environment is stated rather than inherited -- a
    `GITHUB_ACTIONS` an out-of-band runner left behind makes the shipped stager refuse
    before it does anything (#345 lost two runs to exactly that) -- and `GOTOOLCHAIN=local`
    keeps the build on the compiler this root names instead of fetching one.
    """
    environment = {'PATH': f'{go_root / "bin"}:/usr/bin:/bin',
                   'HOME': os.environ.get('HOME', '/tmp'),
                   'LANG': 'C',
                   'TMPDIR': os.environ.get('TMPDIR', '/tmp'),
                   'GOFLAGS': '-mod=vendor',
                   'GOTOOLCHAIN': 'local',
                   'GOPROXY': 'off'}
    result = subprocess.run(
        ['/bin/bash', str(REPOSITORY_ROOT / 'script/build/avm-pin.sh'), '--fixture'],
        cwd=str(REPOSITORY_ROOT), capture_output=True, text=True, timeout=1800,
        env=environment)
    if result.returncode != 0:
        raise SystemExit('the fixture writer did not build: '
                         + (result.stderr or result.stdout).strip())
    binary = Path(result.stdout.strip())
    if not binary.is_file():
        raise SystemExit(f'the fixture writer is not a file: {binary}')
    return binary


def write_launcher(launcher_dir: Path) -> None:
    """The test-owned ``python3`` the *oracle*'s PATH resolves, and its launcher.

    A tree without ``cmd/avm-pin`` takes the binary its PATH names, so this is only the
    parity suite's oracle side; the Go writer is :func:`write_pin_directory`.
    """
    launcher_dir.mkdir(parents=True, exist_ok=True)
    (launcher_dir / 'launcher.py').write_text((HERE / 'launcher.py').read_text())
    shim = launcher_dir / 'python3'
    shim.write_text('#!/bin/sh\n'
                    f'exec "{sys.executable}" "$(dirname "$0")/launcher.py" "$@"\n')
    shim.chmod(0o755)


def write_pin_directory(directory: Path, binary: Path) -> None:
    """The directory a tree's PATH resolves ``avm-pin`` from: one symlink to the build.

    The fixture binary is built outside the boundary and never inside a tree: a tree has no
    ``cmd/avm-pin``, so ``script/build/avm-pin.sh`` answers with this path, and the launcher
    hands its run to it.
    """
    directory.mkdir(parents=True, exist_ok=True)
    link = directory / 'avm-pin'
    if link.exists() or link.is_symlink():
        link.unlink()
    link.symlink_to(binary)


# --- the environment --------------------------------------------------------

def writer_path(go_root: Path, program_dir: Path) -> str:
    """The PATH a writer child runs with; the executable inventory resolves from this one.

    ``program_dir`` holds the programs the launcher path resolves: the fixture ``avm-pin``
    on the Go side, the test-owned ``python3`` on the oracle's.
    """
    return ':'.join([str(program_dir), str(go_root / 'bin'), *BASE_WRITER_PATH])


def resolved_writer_tools(path: str, names: Sequence[str] = WRITER_TOOLS) -> list[str]:
    """Every writer tool as exactly one absolute path, resolved once, outside the boundary.

    Resolution is against ``path`` -- the writer child's own PATH -- and happens here, in
    the supervisor, before any boundary exists: the writer must never be handed an
    inventory resolved from a PATH it does not run with, and ``os.access`` inside the
    boundary is answered by the exec allowlist being proved rather than by the file.
    """
    tools = set()
    for name in names:
        found = shutil.which(name, path=path)
        if found is not None:
            tools.add(os.path.realpath(found))
    return sorted(tools)


def writer_inventory(go_root: Path, program_dir: Path,
                     writer_tools: list[str]) -> list[str]:
    """The explicit executable inventory for the writer-inclusive boundary.

    Shells are named both as the literal a suite starts and as the file it resolves to: on
    a merged-``/usr`` host ``/bin/sh`` *is* ``/usr/bin/sh``, so a realpath-only inventory
    loses every ``/bin`` name. Every file in ``program_dir`` is one of the writer's own
    programs, which is how the fixture ``avm-pin`` enters without being a PATH tool name.
    """
    allowed = set(go_executables(go_root))
    allowed.update(writer_tools)
    for path in SYSTEM_SHELLS:
        if os.access(path, os.X_OK):
            allowed.add(path)
            allowed.add(os.path.realpath(path))
    for path in sorted(Path(program_dir).iterdir()):
        allowed.add(os.path.realpath(path))
    return sorted(allowed)


def environment(*, tree_root: Path, go_root: Path, proxy_url: str, go_version: str,
                program_dir: Path, extra: dict | None = None) -> dict:
    """The environment a writer child runs with, on either side of the differential.

    ``FIXTURE_*`` is the oracle's launcher input: the origin the Python stager resolves
    through and the tree whose modules it imports. The Go writer reads the same origin from
    its own variable, set here, so one URL reaches both engines.
    """
    env = {'PATH': writer_path(go_root, program_dir),
           'HOME': os.environ.get('HOME', '/tmp'),
           'LANG': 'C',
           'PYTHONDONTWRITEBYTECODE': '1',
           'FIXTURE_FIXTURES': str(HERE),
           'FIXTURE_TREE': str(tree_root),
           'FIXTURE_GO_ROOT': str(go_root),
           'FIXTURE_GO_VERSION': go_version,
           'FIXTURE_PROXY_URL': proxy_url,
           # The fixture build's own origin seam (``gopls_upgrade_fixture.go``). A shipped
           # build reads no such variable; the oracle ignores it.
           'AVM_PIN_FIXTURE_GOPLS_PROXY': proxy_url}
    # The writer and its stager child inherit the suite's boundary; the launcher must not
    # try to build a second one. The scratch root travels with the marker because the
    # launcher needs the supervisor's recorded namespace identity to judge the marker.
    for key in ('FIXTURE_SANDBOXED', 'FIXTURE_SANDBOX_ROOT'):
        if os.environ.get(key):
            env[key] = os.environ[key]
    env.update(extra or {})
    return env


# --- observations -----------------------------------------------------------

def entries(root: Path, *, prefixes: tuple[str, ...] = ()) -> dict[str, tuple]:
    """Everything under ROOT: relative path -> (kind, mode, digest).

    Directories are entries too, keyed with a trailing slash, so an extra empty directory
    (a first adoption that created ``data/`` and then failed) or a directory mode
    difference is visible. Symlinks record their target and are never followed. Ownership,
    timestamps and extended attributes are not part of this record; a row that compares
    timestamps takes its own.
    """
    root = Path(root)
    found: dict[str, tuple] = {}
    if not root.exists():
        return found
    directories = [root]
    while directories:
        directory = directories.pop()
        try:
            children = sorted(os.scandir(directory), key=lambda entry: entry.name)
        except FileNotFoundError:
            continue
        for entry in children:
            path = Path(entry.path)
            relative = path.relative_to(root).as_posix()
            info = entry.stat(follow_symlinks=False)
            mode = info.st_mode & 0o777
            if entry.is_symlink():
                found[relative] = ('symlink', mode, os.readlink(path))
            elif entry.is_dir(follow_symlinks=False):
                found[relative + '/'] = ('directory', mode, '')
                directories.append(path)
            elif entry.is_file(follow_symlinks=False):
                found[relative] = ('file', mode,
                                   hashlib.sha256(path.read_bytes()).hexdigest())
            else:
                found[relative] = ('other', mode, '')
    if prefixes:
        found = {name: value for name, value in found.items()
                 if any(name == prefix or name.startswith(prefix) for prefix in prefixes)}
    return found


def mtimes(root: Path, names) -> dict[str, int]:
    """The nanosecond mtime of each named path, absent ones as -1."""
    found = {}
    for name in names:
        try:
            found[name] = (Path(root) / name).lstat().st_mtime_ns
        except OSError:
            found[name] = -1
    return found


def declared_tmpdir(base: Path, prefixes: tuple[str, ...]) -> dict[str, tuple]:
    """The scratch entries under BASE whose names a declared prefix covers."""
    base = Path(base)
    found: dict[str, tuple] = {}
    if not base.is_dir():
        return found
    for entry in sorted(base.iterdir(), key=lambda path: path.name):
        if not any(entry.name.startswith(prefix) for prefix in prefixes):
            continue
        record = entries(entry)
        found[entry.name] = ('directory', entry.lstat().st_mode & 0o777, '')
        for name, value in record.items():
            found[f'{entry.name}/{name}'] = value
    return found


# --- the signal channel -----------------------------------------------------

def await_line(path: Path, bound: float = CHANNEL_BOUND) -> str | None:
    """The complete document at ``path``, or ``None`` if it never was complete.

    Both sides of the channel write with ``write_text``, which creates the path before the
    write lands, so the first look at an existing path can be an empty or truncated
    document. The trailing newline is the byte the writer emits last, so its presence is
    what says the document is whole. ``None`` means the channel never completed within
    ``bound`` -- a writer that died mid-document, not a partial document to parse.
    """
    give_up = time.monotonic() + bound
    while True:
        try:
            document = path.read_bytes().decode('utf-8', 'replace')
        except FileNotFoundError:
            document = ''
        if document.endswith('\n') and document.strip():
            return document.strip()
        if time.monotonic() >= give_up:
            return None
        time.sleep(CHANNEL_POLL)


def consume_request(root: Path, child_pid: int) -> str:
    """Answer the request the supervisor observed and take the path back."""
    request = Path(root) / SIGNAL_REQUEST
    document = await_line(request)
    request.unlink(missing_ok=True)
    if document is None:
        return 'refused: incomplete request'
    return signal_in_session(child_pid, document)


def signal_in_session(child_pid: int, request: str) -> str:
    """SIGTERM -- or, with a ``kill`` prefix, SIGKILL -- to one of this supervisor's children.

    Inside the Linux boundary the pid is namespace-local, so it is translated through
    ``NSpid`` before anything else; and "a session I created" is the *leader*: the child
    this supervisor started, or a descendant of it, because ``bwrap --new-session`` makes
    one of its own on the way in.

    The suite cannot do this itself on every platform: its own ``os.kill`` is refused by the
    OS boundary (the macOS profile denies it), which is the same reason every signal in a
    row travels through this channel.
    """
    document = request.strip()
    sig = signal.SIGTERM
    if document.startswith('kill '):
        sig, document = signal.SIGKILL, document[len('kill '):]
    try:
        requested = int(document)
    except ValueError:
        return MALFORMED_REQUEST
    if requested == child_pid:
        return 'refused: the suite itself is not a writer'
    pid = supervised_pid(requested, child_pid)
    if pid is None:
        return 'refused: pid is not in a session the supervisor created'
    try:
        os.kill(pid, sig)
    except OSError as error:
        return f'refused: {error}'
    return 'sent'


def kill_child(root: Path, pid: int) -> str:
    """SIGKILL a writer the deadline ran out on, through the supervisor that can."""
    result_path = Path(root) / SIGNAL_RESULT
    if result_path.exists():
        result_path.unlink()
    (Path(root) / SIGNAL_REQUEST).write_text(f'kill {pid}\n')
    verdict = await_line(result_path, bound=120)
    return 'no answer from the supervisor' if verdict is None else verdict


def supervised_pid(requested: int, child_pid: int) -> int | None:
    """The pid out here that the request names, if a session this supervisor made owns it."""
    pid = translated_pid(requested)
    if pid is None or pid == child_pid:
        return None
    try:
        owner = os.getsid(pid)
    except OSError:
        return None
    if owner == pid:
        return None
    if owner != child_pid and not descends_from(owner, child_pid):
        return None
    return pid


def translated_pid(requested: int) -> int | None:
    """The pid in the supervisor's own namespace for a pid the child reported."""
    try:
        os.getpgid(requested)
        return requested
    except OSError:
        pass
    if not os.path.isdir('/proc'):
        return None
    for status in Path('/proc').glob('[0-9]*/status'):
        chain = nested_pids(status)
        if chain and chain[-1] == requested:
            return int(status.parent.name)
    return None


def nested_pids(status: Path) -> list[int] | None:
    try:
        text = status.read_text()
    except OSError:
        return None
    for line in text.splitlines():
        if line.startswith('NSpid:'):
            try:
                return [int(value) for value in line.split()[1:]]
            except ValueError:
                return None
    return None


def descends_from(pid: int, ancestor: int, depth: int = 64) -> bool:
    """Whether ``pid`` is a descendant of ``ancestor``."""
    for _ in range(depth):
        try:
            text = Path(f'/proc/{pid}/status').read_text()
        except OSError:
            return False
        parent = next((int(line.split()[1]) for line in text.splitlines()
                       if line.startswith('PPid:')), 0)
        if parent == ancestor:
            return True
        if parent in (0, 1, pid):
            return False
        pid = parent
    return False


def send_signal(root: Path, pid: int) -> str:
    """Ask the supervisor to signal this writer and wait for its verdict."""
    result_path = Path(root) / SIGNAL_RESULT
    if result_path.exists():
        result_path.unlink()
    (Path(root) / SIGNAL_REQUEST).write_text(f'{pid}\n')
    verdict = await_line(result_path, bound=120)
    return 'no answer from the supervisor' if verdict is None else verdict


def request_probe(root: Path, fragment: str, bound: float = 120.0) -> list[str] | None:
    """Ask the supervisor which live processes name FRAGMENT; ``None`` if it did not answer.

    A row that outlives its writer must be able to say so from inside the boundary, and the
    only thing that can see the whole process table from there is the supervisor. The answer
    is one JSON list, because the empty answer -- no survivors -- is an answer.
    """
    result_path = Path(root) / PROBE_RESULT
    if result_path.exists():
        result_path.unlink()
    (Path(root) / PROBE_REQUEST).write_text(json.dumps({'fragment': fragment}) + '\n')
    document = await_line(result_path, bound=bound)
    if document is None:
        return None
    answer = json.loads(document)
    return [str(line) for line in answer]


def answer_probe(root: Path) -> None:
    """The supervisor's half of :func:`request_probe`."""
    request = Path(root) / PROBE_REQUEST
    try:
        fragment = json.loads(request.read_text()).get('fragment', '')
    except (OSError, ValueError):
        fragment = ''
    try:
        lines = process_naming(fragment) if fragment else []
    except Exception as error:  # a probe answers with its failure, never with a hang
        lines = [f'probe failed: {error}']
    (Path(root) / PROBE_RESULT).write_text(json.dumps(lines) + '\n')
    request.unlink(missing_ok=True)


def process_naming(fragment: str) -> list[str]:
    """Host processes whose command line names FRAGMENT (outside the boundary only)."""
    result = subprocess.run(['ps', '-A', '-o', 'pid=,command='], capture_output=True,
                            text=True, timeout=120)
    return [line.strip() for line in result.stdout.splitlines()
            if fragment in line and 'ps -A' not in line]


# --- the boundary proof -----------------------------------------------------
#
# A suite that runs the writer inside the OS boundary has to prove the boundary from
# inside it: the environment marker is inherited, so on its own it proves nothing. The
# legs below are the same ones both suites use, moved here rather than copied, because a
# second copy would be a second answer to "is this run confined".

# A runnable file the writer's own list must not name, so the copy probe asks about an
# identity the boundary never allowlisted. ``false`` first: no writer tool is or starts it,
# so no PATH order can put it in the inventory -- unlike ``true``, which is a writer tool
# and therefore can never be unlisted while the writer's PATH resolves at all.
UNLISTED_CANDIDATES = ('/usr/bin/false', '/bin/false', '/usr/bin/true', '/bin/true')
# The supervisor's resolved writer tool list and its unlisted candidate, so the
# ``--inside`` pass reads the same absolute paths instead of resolving them again under
# the boundary. The candidate's absence travels as ``null``: a leg that could not be made
# refuses, never skips.
WRITER_TOOLS_FILE = 'writer-tools.txt'
UNLISTED_BINARY_FILE = 'unlisted-binary.txt'


@dataclass(frozen=True)
class Proof:
    proven: bool
    detail: str
    allowed_copy: str
    unlisted_copy: str
    off_host: str = ''


def exec_probe(path: str, arguments: Sequence[str]) -> str:
    """'denied' when the boundary refuses, else 'allowed'."""
    try:
        subprocess.run([path, *arguments], capture_output=True, timeout=60)
    except (PermissionError, FileNotFoundError):
        return 'denied'
    except OSError as error:
        return 'denied' if error.errno in (errno.EPERM, errno.EACCES) else 'allowed'
    return 'allowed'


def resolve_unlisted_binary(writer_tools: list[str]) -> str | None:
    """A runnable file the resolved writer list does not name, or ``None``.

    Resolved in the supervisor, outside any boundary, because inside it ``os.access``
    answers with the exec allowlist and the Linux root binds executables one file at a
    time -- either way the leg would be skipped rather than made.
    """
    for candidate in UNLISTED_CANDIDATES:
        resolved = os.path.realpath(candidate)
        if resolved in writer_tools:
            continue
        try:
            mode = os.stat(resolved).st_mode
        except OSError:
            continue
        if stat.S_ISREG(mode) and mode & (stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH):
            return resolved
    return None


def confinement_proof(sandbox, writer_tools: list[str], unlisted: str | None) -> Proof:
    """Prove the boundary from inside it, instead of believing a marker.

    The executable-denial legs are the proof: a direct exec of an allowed binary copied
    into writable scratch (an executable-allowlist identity on macOS, a Landlock rule on
    Linux) and a direct exec of an *unlisted* binary copied into writable scratch must both
    be refused. The off-host TEST-NET leg is attempted but is supplementary, never the
    proof: a host with no route to TEST-NET fails it identically to a denied connect.
    """
    import socket

    try:
        allowed_copy = sandbox.exec_of_copy_denied(writer_tools)
    except Exception as error:  # noqa: BLE001 - any failure is a missing proof
        return Proof(False, f'copy probe failed: {error}', 'error', 'error')
    if allowed_copy != 'denied':
        return Proof(False, f'a copied allowed binary executed ({allowed_copy})',
                     allowed_copy, 'not reached')
    if unlisted is None:
        return Proof(False, 'no unlisted binary was available to copy',
                     allowed_copy, 'skipped')
    directory = Path(tempfile.mkdtemp(prefix='unlisted-'))
    try:
        copy = directory / 'copied-unlisted-binary'
        try:
            shutil.copyfile(unlisted, copy)
        except OSError as error:
            return Proof(False, f'no unlisted binary to copy: {error}',
                         allowed_copy, 'skipped')
        os.chmod(copy, 0o755)
        unlisted_copy = exec_probe(str(copy), ())
    finally:
        remove_tree(directory)
    if unlisted_copy != 'denied':
        return Proof(False, f'a copied unlisted binary executed ({unlisted_copy})',
                     allowed_copy, unlisted_copy)
    off_host = 'skipped'
    try:
        connection = socket.create_connection(('192.0.2.1', 9), timeout=3)
    except TimeoutError:
        off_host = 'timed-out'
    except OSError:
        off_host = 'os-denied'
    else:
        connection.close()
        return Proof(False, 'an off-host connection succeeded', allowed_copy,
                     unlisted_copy, off_host='connected')
    return Proof(True, '', allowed_copy, unlisted_copy, off_host)


def full_inventory(go_root: Path, program_dir: Path, writer_tools: list[str],
                   alternate: Path | None = None) -> list[str]:
    """The boundary's executable inventory: the writer's programs and the selected Go."""
    allowed = set(writer_inventory(go_root, program_dir, writer_tools))
    if alternate is not None:
        allowed |= set(go_executables(alternate))
    return sorted(allowed)
