//go:build !unix

package stateowner

import "errors"

func checkPrivateDir(string) error {
	return errors.New("state owner: the Unix socket service is not supported on this platform")
}
