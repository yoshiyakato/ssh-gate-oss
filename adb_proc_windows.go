//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// hideADBWindow keeps adb.exe from flashing a console window when the GUI
// build (linked with -H windowsgui) starts it.
func hideADBWindow(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
