package mcp

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// hideWindow は、トレイに常駐する GUI から起動したコマンドが、コンソールの窓を開かないようにする。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
