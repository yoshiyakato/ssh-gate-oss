//go:build !windows

package main

import "os/exec"

// hideADBWindow is a no-op outside Windows.
func hideADBWindow(*exec.Cmd) {}
