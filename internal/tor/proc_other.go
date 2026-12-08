//go:build !linux

package tor

import "os/exec"

func setDeathSignal(*exec.Cmd) {}
