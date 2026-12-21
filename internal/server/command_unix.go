//go:build !windows

package server

import "os/exec"

func newProcCommand(argv []string) *exec.Cmd {
	return exec.Command(argv[0], argv[1:]...)
}
