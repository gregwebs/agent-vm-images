//go:build !example_fixture

package main

import "github.com/gregwebs/agent-vm-images/internal/publication"

func baseInputsPublish() func(publication.Request) int { return nil }
