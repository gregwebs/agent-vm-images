package release

import (
	"errors"
	"fmt"
)

const (
	GIB         int64 = 1024 * 1024 * 1024
	Reserve     int64 = 5 * GIB
	TAROverhead int64 = 64 * 1024 * 1024
)

type Filesystem struct {
	Host       string
	Filesystem string
	Path       string
	FreeBytes  int64
}

func ParseFilesystem(value any) (Filesystem, error) {
	object, err := objectKeys(value, "host", "filesystem", "path", "free_bytes")
	if err != nil {
		return Filesystem{}, errors.New("filesystem record requires host/filesystem/path/free_bytes")
	}
	fields := make(map[string]string, 3)
	for _, name := range []string{"host", "filesystem", "path"} {
		text, ok := object[name].(string)
		if !ok || text == "" {
			return Filesystem{}, fmt.Errorf("invalid filesystem %s", name)
		}
		fields[name] = text
	}
	free, ok := integerValue(object["free_bytes"])
	if !ok || free < 0 {
		return Filesystem{}, errors.New("invalid filesystem free bytes")
	}
	return Filesystem{Host: fields["host"], Filesystem: fields["filesystem"], Path: fields["path"],
		FreeBytes: free}, nil
}

func (f Filesystem) JSON() any {
	return map[string]any{"host": f.Host, "filesystem": f.Filesystem, "path": f.Path,
		"free_bytes": f.FreeBytes}
}

// Snapshot parses a storage measurement. The schema is load-bearing: the scratch
// filesystem's free bytes are only ever read from this record.
func Snapshot(value any) (Filesystem, []Filesystem, error) {
	object, ok := value.(map[string]any)
	if !ok || len(object) != 2 {
		return Filesystem{}, nil, errors.New("unknown storage measurement schema")
	}
	scratchValue, okScratch := object["scratch_filesystem"]
	daemonValue, okDaemon := object["daemon_filesystems"]
	if !okScratch || !okDaemon {
		return Filesystem{}, nil, errors.New("unknown storage measurement schema")
	}
	daemonList, ok := daemonValue.([]any)
	if !ok {
		return Filesystem{}, nil, errors.New("daemon filesystems must be a list")
	}
	scratch, err := ParseFilesystem(scratchValue)
	if err != nil {
		return Filesystem{}, nil, err
	}
	daemon := make([]Filesystem, 0, len(daemonList))
	for _, raw := range daemonList {
		record, err := ParseFilesystem(raw)
		if err != nil {
			return Filesystem{}, nil, err
		}
		daemon = append(daemon, record)
	}
	return scratch, daemon, nil
}

type capacityGroup struct {
	host       string
	filesystem string
	freeBytes  int64
	allocation int64
	paths      []string
}

func CapacityCheck(phase string, scratch Filesystem, daemon []Filesystem,
	uncompressed, compressed, build int64, tarBytes *int64) (map[string]any, error) {
	if uncompressed <= 0 || compressed <= 0 || build <= 0 {
		return nil, errors.New("resource caps must be positive")
	}
	tar := compressed + TAROverhead
	if tarBytes != nil {
		tar = *tarBytes
	}
	if tar <= 0 || tar > compressed+TAROverhead {
		return nil, errors.New("tar size exceeds committed framing cap")
	}
	type allocation struct {
		daemon int64
		host   int64
	}
	phases := map[string]allocation{
		"initial": {build + uncompressed + compressed, compressed + 2*tar},
		"build":   {build, 2 * compressed},
		"load":    {build + uncompressed + compressed, tar},
		"stage":   {0, tar},
	}
	selected, ok := phases[phase]
	if !ok {
		return nil, errors.New("unsupported release capacity phase")
	}
	if len(daemon) == 0 {
		return nil, errors.New("daemon storage measurements are mandatory")
	}
	groups := make([]*capacityGroup, 0)
	byKey := make(map[string]*capacityGroup)
	add := func(fs Filesystem, amount int64) {
		key := fs.Host + "\x00" + fs.Filesystem
		group, present := byKey[key]
		if !present {
			group = &capacityGroup{host: fs.Host, filesystem: fs.Filesystem, freeBytes: fs.FreeBytes}
			byKey[key] = group
			groups = append(groups, group)
		}
		if fs.FreeBytes < group.freeBytes {
			group.freeBytes = fs.FreeBytes
		}
		group.allocation += amount
		group.paths = append(group.paths, fs.Path)
	}
	add(scratch, selected.host)
	seen := make(map[string]bool)
	for _, fs := range daemon {
		key := fs.Host + "\x00" + fs.Filesystem
		amount := selected.daemon
		if seen[key] {
			amount = 0
		}
		add(fs, amount)
		seen[key] = true
	}
	filesystems := make([]any, 0, len(groups))
	for _, group := range groups {
		required := group.allocation + Reserve
		paths := make([]any, 0, len(group.paths))
		for _, path := range group.paths {
			paths = append(paths, path)
		}
		filesystems = append(filesystems, map[string]any{
			"free_bytes":       group.freeBytes,
			"allocation_bytes": group.allocation,
			"paths":            paths,
			"host":             group.host,
			"filesystem":       group.filesystem,
			"required_bytes":   required,
		})
		if group.freeBytes < required {
			return nil, fmt.Errorf("insufficient space on %s:%s: %d free; %d required",
				group.host, group.filesystem, group.freeBytes, required)
		}
	}
	return map[string]any{"phase": phase, "filesystems": filesystems}, nil
}

func CheckSpace(path string, additionalBytes int64) error {
	if additionalBytes < 0 {
		return errors.New("invalid remaining allocation")
	}
	free, err := freeBytes(path)
	if err != nil {
		return err
	}
	if free < additionalBytes+Reserve {
		return fmt.Errorf("insufficient capacity: %s: %d free; %d required", path, free,
			additionalBytes+Reserve)
	}
	return nil
}
