//go:build !darwin && !linux

package main

import (
	"os"
	"os/exec"
)

func runSSHWithEcho(_ *exec.Cmd, _, _ *os.File) (bool, error) {
	return false, nil
}
