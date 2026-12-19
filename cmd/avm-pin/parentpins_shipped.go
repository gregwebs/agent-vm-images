//go:build !example_fixture

package main

import (
	"io"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

func refreshPublish() func(*publication.Guard, publication.Request) int { return nil }

func refreshStageRun() func([]string, string, string, io.Writer, io.Writer) int { return nil }

func refreshPlanRun() func([]string, string) ([]string, error) { return nil }
