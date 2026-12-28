//go:build !linux

package main

import (
	"errors"
	"os"
	"os/exec"
)

func configureHarnessGroup(*exec.Cmd) {}

func killHarnessGroup(*os.Process) error { return errors.New("process crash injection requires Linux") }

func harnessWasKilled(error) bool { return false }
