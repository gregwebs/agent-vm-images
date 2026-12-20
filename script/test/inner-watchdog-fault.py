#!/usr/bin/env python3
"""Self-test only: the real host watchdog with a group check that never settles.

`script/test/pinsuite/layerbuild` has to prove that the outer supervisor's
grace outlasts BOTH escalation windows of the watchdog an EGRESS run nests
inside it.
Only a watchdog that always waits its whole grace and then reports the group
present consumes both, so this is a fault injection, not a second watchdog.

The real one is loaded from `host-watchdog.py` beside this file and its `main` is
run with the argv it was given: the seam replaces the group check and nothing
else. `script/test/pinsuite/layerbuild` asserts that the watchdog the runner
configures is exactly that sibling, so moving either file fails the test
instead of quietly exercising something else. This is a committed file rather than a heredoc because
the contracts gate refuses Python embedded in shell sources.

`INNER_WATCHDOG_FAULT_RELEASE` names a file this fixture creates when the SECOND
escalation window closes, i.e. when the nested chain has spent both windows and
the run is once again free to reach its cleanup. The self-test's one-window
control gates cleanup's transcript on that file, so "cleanup completed" there
means the nested chain really did fit inside a one-window grace, rather than that
cleanup happened to start before the first window was over.

usage: python3 inner-watchdog-fault.py [HOST-WATCHDOG ARGUMENTS...]
"""
import importlib.util
import os
import sys
import time
from pathlib import Path

REAL_WATCHDOG = Path(__file__).resolve().with_name('host-watchdog.py')


def load_watchdog(path: Path):
    spec = importlib.util.spec_from_file_location('host_watchdog_fixture', path)
    if spec is None or spec.loader is None:
        sys.stderr.write(f'inner-watchdog-fault: cannot load {path}\n')
        sys.exit(2)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def main(argv):
    watchdog = load_watchdog(REAL_WATCHDOG)
    windows = 0

    def never_empty(process, grace):
        """The group check the real watchdog asks: always present, after the wait."""
        nonlocal windows
        windows += 1
        time.sleep(grace)
        process.poll()
        if windows > 1:
            release = os.environ.get('INNER_WATCHDOG_FAULT_RELEASE')
            if release:
                # Both escalation windows are spent, so the nested chain is no
                # longer what keeps the run from its cleanup.
                Path(release).write_text('released\n')
        return False

    watchdog._group_empty = never_empty
    return watchdog.main([str(REAL_WATCHDOG)] + argv[1:])


if __name__ == '__main__':
    sys.exit(main(sys.argv))
