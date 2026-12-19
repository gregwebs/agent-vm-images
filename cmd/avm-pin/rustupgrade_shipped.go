//go:build !example_fixture

package main

import "github.com/gregwebs/agent-vm-images/internal/publication"

func rustUpgradePublish() func(*publication.Guard, publication.Request) int { return nil }
