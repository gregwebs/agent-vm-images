#!/usr/bin/env python3
"""Record every invocation the unmodified dsh-upgrade.py suite makes.

This is the differential's Python side. It loads `script/test/dsh-upgrade.py` and
calls its `main()` exactly as it is committed -- no case is edited to fit the
recorder -- and records what each entry-point invocation was handed and what
came back:

* the argv, the working directory and the full environment the suite passed;
* the case's fixture tree before the run, from the Go census binary (so both
  sides of the comparison use one census);
* the exit status, the combined output bytes and the fixture's event log;
* the fixture tree after the run.

It also counts the `... PASS` lines the suite printed, and refuses to write
anything at all when a cell's output carries the Python fixture's own assertion
failure: such a cell measures the fixture, not the program, and cannot be
compared.
"""
import argparse
import base64
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
SUITE = ROOT / 'script/test/dsh-upgrade.py'
UPGRADE = '/images/tools/dsh/upgrade-dsh.sh'


def census(binary, root):
    """Every entry under one case root, from the Go census binary."""
    result = subprocess.run([binary, 'census', str(root)], capture_output=True, text=True)
    if result.returncode:
        raise SystemExit('census of %s failed: %s' % (root, result.stderr.strip() or 'no diagnostic'))
    return json.loads(result.stdout)


class Tee:
    """Pass stdout through and count the suite's PASS lines as whole lines."""

    def __init__(self, stream):
        self.stream = stream
        self.pending = ''
        self.pass_lines = 0

    def write(self, text):
        self.stream.write(text)
        self.pending += text
        while '\n' in self.pending:
            line, self.pending = self.pending.split('\n', 1)
            if line.endswith(' PASS'):
                self.pass_lines += 1

    def flush(self):
        self.stream.flush()

    def isatty(self):
        return False


class Recorder:
    """The subprocess.Popen subclass that records the suite's invocations."""

    def __init__(self, census_binary):
        self.census = census_binary
        self.cells = []
        self.ordinals = {}
        self.case_dirs = set()
        self.header = {
            'kind': 'header',
            'outer_env': dict(os.environ),
            'repo': str(ROOT),
            'home': os.environ.get('HOME', ''),
            'tmp': os.environ.get('TMPDIR', ''),
        }

    def install(self):
        recorder = self
        original = subprocess.Popen

        class RecordingPopen(original):
            def __init__(self, argv, *args, **kwargs):
                super().__init__(argv, *args, **kwargs)
                recorder.started(self, list(argv), kwargs)

            def wait(self, *args, **kwargs):
                status = super().wait(*args, **kwargs)
                recorder.finished(self, status)
                return status

        subprocess.Popen = RecordingPopen

    def started(self, process, argv, kwargs):
        # Only the shipped entry point is a cell. Everything else the suite starts
        # (the fixture writer's build, a census, the label helper) is fixture or
        # suite work, and is not an invocation of the subject.
        if len(argv) < 2 or os.path.basename(argv[0]) != 'bash' or not str(argv[1]).endswith(UPGRADE):
            return
        case_root = Path(argv[1]).parents[3]
        name = case_root.name
        self.ordinals[name] = self.ordinals.get(name, 0) + 1
        self.case_dirs.add(name)
        record = {
            'kind': 'cell',
            'case': name,
            'ordinal': self.ordinals[name],
            'rotation': 1,
            'argv': argv,
            'cwd': kwargs.get('cwd') or os.getcwd(),
            'env': dict(kwargs.get('env') or os.environ),
            'pre': census(self.census, case_root),
            'status': None,
            'output_b64': '',
            'events_b64': '',
            'post': [],
            'completed': False,
            'roots': {'case': str(case_root), 'repo': str(ROOT),
                      'home': os.environ.get('HOME', ''), 'tmp': os.environ.get('TMPDIR', '')},
        }
        process.recording = record
        process.recording_stream = kwargs.get('stdout')
        self.cells.append(record)

    def finished(self, process, status):
        record = getattr(process, 'recording', None)
        if record is None or record['completed']:
            return
        stream = getattr(process, 'recording_stream', None)
        output = b''
        if stream is not None and hasattr(stream, 'seek'):
            position = stream.tell()
            stream.seek(0)
            output = stream.read()
            stream.seek(position)
        for marker in (b'Traceback (most recent call last)', b'AssertionError'):
            if marker in output:
                raise SystemExit('cell %s#%d carries %r: the Python fixture failed its own assertion, '
                                 'so the cell measures the fixture' % (record['case'], record['ordinal'], marker))
        root = Path(record['roots']['case'])
        events = root / 'events.jsonl'
        record['status'] = status
        record['output_b64'] = base64.b64encode(output).decode()
        record['events_b64'] = base64.b64encode(events.read_bytes() if events.is_file() else b'').decode()
        record['post'] = census(self.census, root)
        record['completed'] = True


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', required=True, help='where to write the record (renamed into place at the end)')
    parser.add_argument('--census', required=True, help='the Go census binary')
    arguments = parser.parse_args()

    specification = importlib.util.spec_from_file_location('dsh_upgrade_suite', SUITE)
    module = importlib.util.module_from_spec(specification)
    specification.loader.exec_module(module)

    recorder = Recorder(arguments.census)
    recorder.install()
    tee = Tee(sys.stdout)
    original = sys.stdout
    sys.stdout = tee
    try:
        module.main()
    finally:
        sys.stdout = original
    if not recorder.cells:
        raise SystemExit('the recorder intercepted no invocation of the entry point: the hook is not installed, '
                         'and a record of nothing must not be written')
    unfinished = [cell for cell in recorder.cells if not cell['completed']]
    if unfinished:
        raise SystemExit('%d invocation(s) never returned: %s' % (
            len(unfinished), ', '.join('%s#%d' % (cell['case'], cell['ordinal']) for cell in unfinished)))
    trailer = {'kind': 'trailer', 'invocations': len(recorder.cells),
               'case_dirs': len(recorder.case_dirs), 'pass_lines': tee.pass_lines}
    handle, temporary = tempfile.mkstemp(dir=str(Path(arguments.out).parent))
    with os.fdopen(handle, 'w') as output:
        output.write(json.dumps(recorder.header) + '\n')
        for cell in recorder.cells:
            output.write(json.dumps(cell) + '\n')
        output.write(json.dumps(trailer) + '\n')
    os.replace(temporary, arguments.out)


if __name__ == '__main__':
    main()
