package layerbuild

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// remainingSeconds rounds up to the next whole second so a fresh phase does
// not lose its first second to sub-second clock movement, matching the shell's
// integer SECONDS arithmetic.
func remainingSeconds(deadline, now time.Time) int {
	delta := deadline.Sub(now)
	if delta <= 0 {
		return 0
	}
	return int((delta + time.Second - 1) / time.Second)
}

func waitStatus(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	return 1
}

// stream runs one watchdog command and tees its combined output to the phase
// log and the runner's own streams. Every child keeps the inherited process
// group and session so the outer watchdog's killpg reaches tee and any nested
// watchdog exactly as it did under bash.
func (r *runner) stream(logPath string, seconds int, grace float64, watchdog string, argv []string) (int, bool) {
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		_, _ = fmt.Fprintf(r.stderr, "layer-build: cannot create pipeline: %v\n", err)
		return 1, false
	}
	watchdogArgs := append([]string{watchdog, "--grace-seconds", formatGrace(grace), strconv.Itoa(seconds)}, argv...)
	watchdogCmd := exec.Command("python3", watchdogArgs...)
	watchdogCmd.Stdout = writeEnd
	watchdogCmd.Stderr = writeEnd
	teeCmd := exec.Command("tee", "-a", logPath)
	teeCmd.Stdin = readEnd
	teeCmd.Stdout = r.stdout
	teeCmd.Stderr = r.stderr
	if err := teeCmd.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		_, _ = fmt.Fprintf(r.stderr, "layer-build: cannot start tee: %v\n", err)
		return 1, true
	}
	if err := watchdogCmd.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		_ = teeCmd.Wait()
		_, _ = fmt.Fprintf(r.stderr, "layer-build: cannot start watchdog: %v\n", err)
		return 127, false
	}
	_ = readEnd.Close()
	_ = writeEnd.Close()
	watchdogStatus := waitStatus(watchdogCmd.Wait())
	teeStatus := waitStatus(teeCmd.Wait())
	if watchdogStatus == 0 && teeStatus == 0 {
		return 0, false
	}
	transcriptLost := teeStatus != 0
	if watchdogStatus != 0 {
		return watchdogStatus, transcriptLost
	}
	return 1, transcriptLost
}

// timed runs a normal host command with the one-second kill grace.
func (r *runner) timed(label string, seconds int, argv ...string) (int, bool) {
	return r.runTimed(label, seconds, float64(r.bounds.KillGraceSeconds), r.watchdog, argv)
}

// runTimed clamps a command to the phase deadline, records its argv and
// duration, and leaves ACTIVE set when a signal ends the foreground pipeline so
// cleanup records the interrupted command.
func (r *runner) runTimed(label string, seconds int, grace float64, watchdog string, argv []string) (int, bool) {
	if status := r.pendingStatus(); status != 0 {
		return status, true
	}
	remaining := remainingSeconds(r.phaseDeadline, time.Now())
	if seconds > remaining {
		seconds = remaining
	}
	if seconds <= 0 {
		r.appendDurations(fmt.Sprintf("%s seconds=0 status=skipped-deadline\n", label))
		return 1, false
	}
	r.recordCommand(label, argv)
	r.active = label
	r.activeStart = time.Now()
	logPath := r.logPath(label)
	if err := truncateEvidence(logPath); err != nil {
		r.noteIOError(err)
		return 1, false
	}
	status, _ := r.stream(logPath, seconds, grace, watchdog, argv)
	if pending := r.pendingStatus(); pending != 0 {
		return pending, true
	}
	r.active = ""
	elapsed := int(time.Since(r.activeStart) / time.Second)
	r.appendDurations(fmt.Sprintf("%s seconds=%d status=%d\n", label, elapsed, status))
	return status, false
}

func (r *runner) logPath(label string) string {
	return filepath.Join(r.evid, label+".log")
}
