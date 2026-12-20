//go:build linux

package goplsfixture

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	landlockCreateRuleset = 444
	landlockAddRule       = 445
	landlockRestrictSelf  = 446
	landlockCreateVersion = 1
	landlockRulePath      = 1
	landlockExecute       = 1
	prSetNoNewPrivs       = 38
	openPath              = 0x200000
	execRestrictedEnv     = "FIXTURE_EXEC_RESTRICTED"

	siocgifflags = 0x8913
	siocsifflags = 0x8914
	iffUp        = 0x1
)

// PrepareSecondPass completes the Linux boundary inside the new namespaces:
// bubblewrap is a filesystem view, so loopback must be raised and Landlock must
// deny direct exec of paths outside the declared inventory.
func PrepareSecondPass(executables []string) error {
	if err := bringUpLoopback(); err != nil {
		return fmt.Errorf("cannot raise namespace loopback: %w", err)
	}
	if os.Getenv(execRestrictedEnv) == "1" {
		return nil
	}
	// Landlock restricts the calling thread, not every thread of the process.
	// Keep the inside process on this thread so every child it starts inherits
	// the restriction instead of racing a scheduler migration.
	runtime.LockOSThread()
	return restrictExec(executables)
}

func bringUpLoopback() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(fd) }()
	var request [40]byte
	copy(request[:16], "lo")
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(siocgifflags), uintptr(unsafe.Pointer(&request[0]))); errno != 0 {
		return errno
	}
	flags := binary.NativeEndian.Uint16(request[16:18])
	if flags&iffUp != 0 {
		return nil
	}
	binary.NativeEndian.PutUint16(request[16:18], flags|iffUp)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(siocsifflags), uintptr(unsafe.Pointer(&request[0]))); errno != 0 {
		return errno
	}
	return nil
}

func restrictExec(executables []string) error {
	version, _, errno := syscall.Syscall(landlockCreateRuleset, 0, 0, landlockCreateVersion)
	if errno != 0 {
		return fmt.Errorf("landlock is required for the Linux direct-exec restriction and is not available (%v)", errno)
	}
	if version < 1 {
		return errors.New("landlock reported no usable ABI version")
	}
	allowed := map[string]bool{}
	for _, path := range executables {
		allowed[path] = true
		resolved := path
		if target, err := filepath.EvalSymlinks(path); err == nil {
			resolved = target
		}
		allowed[resolved] = true
		for _, interpreter := range programInterpreters(resolved) {
			allowed[interpreter] = true
		}
	}
	var attribute [8]byte
	binary.LittleEndian.PutUint64(attribute[:], landlockExecute)
	ruleset, _, errno := syscall.Syscall(landlockCreateRuleset,
		uintptr(unsafe.Pointer(&attribute[0])), uintptr(len(attribute)), 0)
	if errno != 0 {
		return fmt.Errorf("landlock create ruleset: %w", errno)
	}
	defer func() { _ = syscall.Close(int(ruleset)) }()
	for path := range allowed {
		descriptor, err := syscall.Open(path, openPath|syscall.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("landlock open %s: %w", path, err)
		}
		var rule [12]byte
		binary.LittleEndian.PutUint64(rule[0:8], landlockExecute)
		binary.LittleEndian.PutUint32(rule[8:12], uint32(descriptor))
		_, _, errno := syscall.Syscall6(landlockAddRule, ruleset, landlockRulePath,
			uintptr(unsafe.Pointer(&rule[0])), 0, 0, 0)
		_ = syscall.Close(descriptor)
		if errno != 0 {
			return fmt.Errorf("landlock add rule %s: %w", path, errno)
		}
	}
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("cannot set no_new_privs: %w", errno)
	}
	if _, _, errno := syscall.Syscall(landlockRestrictSelf, ruleset, 0, 0); errno != 0 {
		return fmt.Errorf("landlock restrict self: %w", errno)
	}
	_ = os.Setenv(execRestrictedEnv, "1")
	return nil
}

const elfProgramInterpreter = 3

// programInterpreters returns the loader or shebang target a listed executable
// starts through; Landlock checks that exec as well.
func programInterpreters(path string) []string {
	handle, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = handle.Close() }()
	head := make([]byte, 64)
	if _, err := io.ReadFull(handle, head); err != nil && len(head) < 4 {
		return nil
	}
	if string(head[:2]) == "#!" {
		if _, err := handle.Seek(2, io.SeekStart); err != nil {
			return nil
		}
		line, err := bufio.NewReader(handle).ReadString('\n')
		if err != nil && line == "" {
			return nil
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || !filepath.IsAbs(fields[0]) {
			return nil
		}
		out := []string{fields[0]}
		if resolved, err := filepath.EvalSymlinks(fields[0]); err == nil && resolved != fields[0] {
			out = append(out, resolved)
		}
		return out
	}
	if string(head[:4]) != "\x7fELF" {
		return nil
	}
	name := elfInterpreter(handle, head)
	if name == "" || !filepath.IsAbs(name) {
		return nil
	}
	out := []string{name}
	if resolved, err := filepath.EvalSymlinks(name); err == nil {
		out = append(out, resolved)
	}
	return out
}

func elfInterpreter(handle *os.File, head []byte) string {
	order := binary.ByteOrder(binary.LittleEndian)
	if head[5] != 1 {
		order = binary.BigEndian
	}
	wide := head[4] == 2
	var phoff, phentsize, phnum uint64
	if wide {
		phoff = order.Uint64(head[32:40])
		phentsize = uint64(order.Uint16(head[54:56]))
		phnum = uint64(order.Uint16(head[56:58]))
	} else {
		phoff = uint64(order.Uint32(head[28:32]))
		phentsize = uint64(order.Uint16(head[42:44]))
		phnum = uint64(order.Uint16(head[44:46]))
	}
	table := make([]byte, phentsize*phnum)
	if _, err := handle.ReadAt(table, int64(phoff)); err != nil {
		return ""
	}
	for index := uint64(0); index < phnum; index++ {
		entry := table[index*phentsize : (index+1)*phentsize]
		if uint64(len(entry)) < phentsize || order.Uint32(entry[0:4]) != elfProgramInterpreter {
			continue
		}
		var offset, size uint64
		if wide {
			offset = order.Uint64(entry[8:16])
			size = order.Uint64(entry[32:40])
		} else {
			offset = uint64(order.Uint32(entry[4:8]))
			size = uint64(order.Uint32(entry[16:20]))
		}
		raw := make([]byte, size)
		if _, err := handle.ReadAt(raw, int64(offset)); err != nil {
			return ""
		}
		if split := strings.IndexByte(string(raw), 0); split >= 0 {
			raw = raw[:split]
		}
		return string(raw)
	}
	return ""
}
