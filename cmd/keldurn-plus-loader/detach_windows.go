package main

import (
	"os/exec"
	"syscall"
)

// detach starts the game without a console window (the client is a console-subsystem program)
// and outside the loader's console group, so it keeps running after the loader exits.
func detach(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	const createNewProcessGroup = 0x00000200
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | createNewProcessGroup}
}
