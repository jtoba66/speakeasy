package tor

import (
	"os/exec"
	"syscall"
)

// setDeathSignal stops tor if this process dies without calling Close.
func setDeathSignal(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
