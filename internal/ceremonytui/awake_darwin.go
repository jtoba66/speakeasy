package ceremonytui

import (
	"os"
	"os/exec"
	"strconv"
)

// keepAwake stops the Mac from sleeping while this program runs
// (caffeinate exits with it). Best effort.
func keepAwake() func() {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if cmd.Start() != nil {
		return func() {}
	}
	return func() { cmd.Process.Kill(); cmd.Wait() }
}
