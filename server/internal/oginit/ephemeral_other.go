//go:build !linux

package oginit

import "errors"

var errNonLinuxTmpfsUnavailable = errors.New("tmpfs verification requires Linux")

func verifyTmpfsMount(string) error {
	return errNonLinuxTmpfsUnavailable
}
