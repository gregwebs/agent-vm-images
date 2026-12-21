//go:build example_fixture

package main

import (
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

func fixtureStageScript() string { return os.Getenv("AVM_PIN_PARENT_PINS_STAGER") }

func refreshPublish() func(*publication.Guard, publication.Request) int {
	return func(guard *publication.Guard, request publication.Request) int {
		seams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
		if err != nil {
			return refuse("parent-pins: ", 2, err.Error())
		}
		seams.Capture = os.Getenv(fixtureCaptureVariable)
		return publication.PublishWithSeamsGuard(request, guard, seams)
	}
}

func refreshStageRun() func([]string, string, string, io.Writer, io.Writer) int {
	return func(selection []string, root, out string, stdout, stderr io.Writer) int {
		script := fixtureStageScript()
		if script == "" {
			return -1
		}
		argv := append([]string{script}, selection...)
		argv = append(argv, "--root", root, "--out", out)
		command := exec.Command(script, argv[1:]...)
		command.Stdout = stdout
		command.Stderr = stderr
		if err := command.Run(); err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				return exit.ExitCode()
			}
			return 1
		}
		return 0
	}
}

func refreshPlanRun() func([]string, string) ([]string, error) {
	return func(selection []string, root string) ([]string, error) {
		script := fixtureStageScript()
		if script == "" {
			return nil, nil
		}
		argv := append([]string{script}, selection...)
		argv = append(argv, "--root", root)
		command := exec.Command(script, argv[1:]...)
		var stdout strings.Builder
		command.Stdout = &stdout
		command.Stderr = os.Stderr
		if err := command.Run(); err != nil {
			return nil, err
		}
		paths := []string{}
		for _, line := range strings.Split(stdout.String(), "\n") {
			if line != "" {
				paths = append(paths, line)
			}
		}
		return paths, nil
	}
}
