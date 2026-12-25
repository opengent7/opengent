//go:build linux

package oginit

import (
	"errors"
	"strconv"
	"strings"
)

// external: Linux RLIMIT_AS via shell builtin avoids fork-exec race before exec
func wrapVerifyCommandWithMemoryLimit(command []string, maxMemoryMB int) ([]string, error) {
	if maxMemoryMB <= 0 {
		return command, nil
	}
	if len(command) == 0 || strings.HasPrefix(command[0], "-") {
		return nil, errors.New("verify command executable must not be empty or start with '-'")
	}
	limitKB := int64(maxMemoryMB) * 1024
	wrapped := make([]string, 0, len(command)+5)
	wrapped = append(wrapped, "/bin/sh", "-c", `ulimit -v "$1" && shift && exec "$@"`, "og-verify-memlimit", strconv.FormatInt(limitKB, 10))
	wrapped = append(wrapped, command...)
	return wrapped, nil
}
