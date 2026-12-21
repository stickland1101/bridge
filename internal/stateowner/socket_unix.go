//go:build unix

package stateowner

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func checkPrivateDir(path string) error {
	dir, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("state owner: socket directory: %w", err)
	}
	owner, ok := dir.Sys().(*syscall.Stat_t)
	if !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 || !ok || owner.Uid != uint32(os.Geteuid()) {
		return errors.New("state owner: socket directory must be private and owned by the service UID")
	}
	return nil
}
