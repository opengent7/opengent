//go:build !linux

package oginit

import "errors"

func wrapVerifyCommandWithMemoryLimit(command []string, maxMemoryMB int) ([]string, error) {
	if maxMemoryMB <= 0 {
		return command, nil
	}
	return nil, errors.New("verify max_memory_mb enforcement requires Linux")
}
