//go:build !linux

package systemd

import (
	"errors"
	"os"
)

func openProcessIdentity(string, string, record, int) (*os.Root, error) {
	return nil, errors.New("SSH identity delivery requires Linux systemd and verified tmpfs")
}
