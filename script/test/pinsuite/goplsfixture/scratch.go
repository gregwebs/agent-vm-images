package goplsfixture

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// RemoveTree deletes a test scratch tree after making every directory and file
// writable. Go writes its module and build caches read-only, so os.RemoveAll alone
// cannot unlink them. It returns the failures and prints each one to stderr, so a
// leaked tree is never invisible.
func RemoveTree(path string) []string {
	failures := []string{}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return failures
	}
	chmodFailures := []string{}
	_ = filepath.WalkDir(path, func(current string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			if chmodErr := os.Chmod(current, 0o700); chmodErr != nil {
				chmodFailures = append(chmodFailures, fmt.Sprintf("%s: %v", current, chmodErr))
			}
		} else {
			if chmodErr := os.Chmod(current, 0o600); chmodErr != nil {
				chmodFailures = append(chmodFailures, fmt.Sprintf("%s: %v", current, chmodErr))
			}
		}
		return nil
	})
	if err := os.RemoveAll(path); err != nil {
		failures = append(failures, fmt.Sprintf("%s: %v", path, err))
		failures = append(failures, chmodFailures...)
	}
	if _, err := os.Lstat(path); err == nil {
		failures = append(failures, fmt.Sprintf("%s: still present", path))
	}
	if len(failures) > 0 {
		fmt.Fprintf(os.Stderr, "scratch: could not remove the test scratch tree %s: %s\n",
			path, strings.Join(failures, "; "))
	}
	return failures
}

// DirectoryMode is the mode a directory this process creates gets: 0777 with the
// umask removed.
func DirectoryMode() int {
	current := syscall.Umask(0o022)
	syscall.Umask(current)
	return 0o777 &^ current
}
