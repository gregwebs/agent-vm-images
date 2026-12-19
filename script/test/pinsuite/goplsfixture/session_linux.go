//go:build linux

package goplsfixture

import "syscall"

// Linux syscall lacks a Getsid wrapper; the raw syscall returns the session id
// of the process without changing it.
func sessionOwner(pid int) (int, error) {
	sid, _, errno := syscall.Syscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		return 0, errno
	}
	return int(sid), nil
}
