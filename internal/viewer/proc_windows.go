package viewer

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Not HideWindow: that would also start the viewer's own window hidden.
func hideConsole(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
