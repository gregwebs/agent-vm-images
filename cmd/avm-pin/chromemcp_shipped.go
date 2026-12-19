//go:build !example_fixture

package main

import "github.com/gregwebs/agent-vm-images/internal/publication"

func chromeMCPPublish() func(publication.Request) int { return nil }
