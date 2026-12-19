//go:build !windows

package release

import (
	"os"
	"strconv"
	"syscall"
)

func freeBytes(path string) (int64, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(path, &stats); err != nil {
		return 0, err
	}
	return int64(stats.Bavail) * int64(stats.Bsize), nil
}

func deviceNumber(info os.FileInfo) (string, error) {
	stats, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", os.ErrInvalid
	}
	return strconv.FormatUint(uint64(stats.Dev), 10), nil
}

func allocatedBytes(info os.FileInfo) (int64, error) {
	stats, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, os.ErrInvalid
	}
	return int64(stats.Blocks) * 512, nil
}
