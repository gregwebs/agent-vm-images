package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// PeakSampler is the interface build and verify use so tests can replace the
// background sampler without racing a real timer.
type PeakSampler interface {
	Start()
	Stop() error
	AddPath(path string)
	Output() string
}

type Sampler struct {
	output string
	paths  []string
	daemon func() (any, error)

	mu      sync.Mutex
	stop    chan struct{}
	done    chan struct{}
	started bool
	err     error
	samples []map[string]any
}

func NewSampler(output string, paths []string, daemon func() (any, error)) *Sampler {
	copied := append([]string(nil), paths...)
	return &Sampler{output: output, paths: copied, daemon: daemon, stop: make(chan struct{}),
		done: make(chan struct{})}
}

func (s *Sampler) Output() string { return s.output }

func (s *Sampler) AddPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, path)
}

func (s *Sampler) pathsSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func (s *Sampler) Start() {
	s.started = true
	go func() {
		defer close(s.done)
		s.sampleLoop()
	}()
}

func (s *Sampler) sampleLoop() {
	interval := 2 * time.Second
	if s.daemon != nil {
		interval = 15 * time.Second
	}
	for {
		if err := s.sampleOnce(interval); err != nil {
			s.err = err
			return
		}
		select {
		case <-s.stop:
			return
		case <-time.After(interval):
		}
	}
}

func (s *Sampler) sampleOnce(interval time.Duration) error {
	records := make([]any, 0)
	for _, path := range s.pathsSnapshot() {
		free, err := freeBytes(path)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		device, err := deviceNumber(info)
		if err != nil {
			return err
		}
		var logical, allocated int64
		err = filepath.WalkDir(path, func(member string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if errors.Is(walkErr, os.ErrNotExist) {
					return nil
				}
				return walkErr
			}
			if member == path {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			if info.Mode().IsRegular() {
				logical += info.Size()
				allocatedNow, err := allocatedBytes(info)
				if err != nil {
					return err
				}
				allocated += allocatedNow
			}
			return nil
		})
		if err != nil {
			return err
		}
		records = append(records, map[string]any{
			"path":            path,
			"filesystem":      device,
			"free_bytes":      free,
			"logical_bytes":   logical,
			"allocated_bytes": allocated,
		})
	}
	value := map[string]any{"time": float64(time.Now().UnixNano()) / 1e9, "paths": records}
	if s.daemon != nil {
		measured, err := s.daemon()
		if err != nil {
			return err
		}
		value["daemon"] = measured
	}
	s.samples = append(s.samples, value)
	intervalSeconds := 2
	if s.daemon != nil {
		intervalSeconds = 15
	}
	document := map[string]any{
		"interval_seconds": intervalSeconds,
		"measurement":      "sampled lower-bound peaks; free-space deltas include other host activity",
		"samples":          s.samples,
	}
	return atomicJSON(s.output, document)
}

func (s *Sampler) Stop() error {
	if !s.started {
		return nil
	}
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	timeout := time.After(75 * time.Second)
	select {
	case <-s.done:
	case <-timeout:
		return errors.New("peak sampling failed: timed out")
	}
	if s.err != nil {
		return fmt.Errorf("peak sampling failed: %v", s.err)
	}
	return nil
}
