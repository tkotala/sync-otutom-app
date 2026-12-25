//go:build !windows

package node

import "os/exec"

func hideWindow(*exec.Cmd) {}
