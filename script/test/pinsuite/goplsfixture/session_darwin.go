//go:build darwin

package goplsfixture

import "syscall"

func sessionOwner(pid int) (int, error) {
	return syscall.Getsid(pid)
}
