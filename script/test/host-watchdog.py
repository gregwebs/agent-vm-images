#!/usr/bin/env python3
"""Run a command under a wall-clock watchdog.

macOS ships no guaranteed ``timeout`` utility, so host harnesses use this to
bound an individual ``docker buildx build`` or probe container. The command runs
in its own session/process group, so on timeout the WHOLE group is signalled
(SIGTERM, then SIGKILL): no build, container client or daemon-side helper is
orphaned, and the harness's own cleanup traps still run on the SIGTERM.

The escalation does NOT depend on the group leader exiting: a grandchild that
ignores SIGTERM (or is reparented) survives a leader-only wait, so the group is
polled until it is actually empty and then SIGKILLed. An inherited SIGINT,
SIGTERM or SIGHUP is forwarded to the child group before the watchdog exits, and
the handlers are installed before the command is started, so there is no moment
at which the command exists and no signal can be forwarded to it: a signal that
arrives while it is being started is replayed against its group once it exists.

Usage: host-watchdog.py [--grace-seconds SECONDS] SECONDS COMMAND [ARG...]

Exit status mirrors coreutils ``timeout``: the command's own status, the
signal-derived 128+N when the command is killed by a signal, or 124 when the
watchdog itself fired.
"""

import os
import signal
import subprocess
import sys
import time

TERM_GRACE_SECONDS = 10
# How often to re-check whether any process in the child group is still alive.
POLL_SECONDS = 0.05


def main(argv):
    global TERM_GRACE_SECONDS
    if len(argv) > 1 and argv[1] == "--grace-seconds":
        try:
            grace = float(argv[2])
            if not 0 < grace < float("inf"):
                raise ValueError
        except (IndexError, ValueError):
            sys.stderr.write("host-watchdog: grace must be positive and finite\n")
            return 2
        TERM_GRACE_SECONDS = grace
        argv = [argv[0]] + argv[3:]
    if len(argv) < 3:
        sys.stderr.write(
            "usage: host-watchdog.py [--grace-seconds SECONDS] SECONDS COMMAND [ARG...]\n"
        )
        return 2
    try:
        seconds = float(argv[1])
    except ValueError:
        sys.stderr.write("host-watchdog: not a number of seconds: %r\n" % (argv[1],))
        return 2
    if seconds <= 0:
        sys.stderr.write("host-watchdog: seconds must be positive: %r\n" % (argv[1],))
        return 2

    command = argv[2:]
    process = None
    pending = []
    handlers = {}

    def forward(signum, _frame):
        if process is None:
            # The command is still being started, so there is no group to forward
            # to yet and exiting now would leave an unsupervised command behind.
            # The signal is replayed against the group as soon as it exists.
            pending.append(signum)
            return
        _diagnose(
            "host-watchdog: received %s; killing process group\n"
            % _signal_name(signum)
        )
        _terminate(process)
        signal.signal(signum, signal.SIG_DFL)
        os.kill(os.getpid(), signum)

    # Armed BEFORE the command is created. A caller's readiness signal is usually
    # the command's own first output, so a caller that acts on it must never find
    # a watchdog that cannot reach the command: a signal arriving while `Popen`
    # was starting the command, before the handlers were installed, killed the
    # watchdog with the default disposition and left the command unsignalled and
    # running under no supervisor at all.
    try:
        for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            try:
                handlers[signum] = signal.signal(signum, forward)
            except (ValueError, OSError, AttributeError):
                pass

        try:
            process = subprocess.Popen(command, start_new_session=True)
        except OSError as error:
            sys.stderr.write("host-watchdog: cannot run %r: %s\n" % (command[0], error))
            return 127
        while pending:
            forward(pending.pop(0), None)
        try:
            status = process.wait(timeout=seconds)
        except subprocess.TimeoutExpired:
            _diagnose(
                "host-watchdog: command timed out after %gs; killing process group\n"
                % (seconds,)
            )
            _terminate(process)
            return 124
    finally:
        for signum, previous in handlers.items():
            try:
                signal.signal(signum, previous)
            except (ValueError, OSError):
                pass

    # Mirror a shell: a signal-terminated child reports 128 + signal number.
    return status if status >= 0 else 128 - status


def _diagnose(message):
    """Say what the watchdog is doing without making the log the outcome.

    A watchdog in a pipeline usually shares stderr with a reader that the same
    signal killed -- `... 2>&1 | tee log` is how every harness here streams a
    child -- so this write can fail with EPIPE exactly when it matters most. A
    failure to describe the forwarding must never replace the forwarding: the
    group is still SIGTERMed and SIGKILLed, and the caller still sees the status
    and the evidence.
    """
    try:
        sys.stderr.write(message)
        sys.stderr.flush()
    except (OSError, ValueError):
        pass


def _signal_name(signum):
    try:
        return signal.Signals(signum).name
    except ValueError:
        return "signal %d" % signum


def _signal_group(pid, signum):
    try:
        os.killpg(pid, signum)
    except ProcessLookupError:
        return False
    except PermissionError:
        return False
    return True


def _group_alive(pid):
    """True while any process remains in the child's process group."""
    try:
        os.killpg(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def _group_empty(process, grace):
    deadline = time.monotonic() + grace
    while time.monotonic() < deadline:
        # Reap the leader if it has exited so its zombie does not keep the
        # group looking alive.
        process.poll()
        if not _group_alive(process.pid):
            return True
        time.sleep(POLL_SECONDS)
    process.poll()
    return not _group_alive(process.pid)


def _terminate(process):
    """SIGTERM the child's process group, escalating to SIGKILL after a grace.

    The escalation runs even when the group leader has already exited: the
    group, not the leader, is what must be observed as empty.
    """
    _signal_group(process.pid, signal.SIGTERM)
    if _group_empty(process, TERM_GRACE_SECONDS):
        return
    _signal_group(process.pid, signal.SIGKILL)
    _group_empty(process, TERM_GRACE_SECONDS)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
