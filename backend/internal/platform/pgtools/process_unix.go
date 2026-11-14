//go:build unix

package pgtools

import (
	"os/exec"
	"syscall"
)

// isolate runs the tool in its own process group and kills the whole group on
// cancel, so wrapper scripts cannot leave children behind.
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
