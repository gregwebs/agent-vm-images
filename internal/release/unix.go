//go:build !windows

package release

import "syscall"

func openDeviceRW(path string) (int, error) {
	return syscall.Open(path, syscall.O_RDWR, 0)
}

func closeDescriptor(descriptor int) error {
	return syscall.Close(descriptor)
}
