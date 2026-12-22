//go:build linux

package oginit

import (
	"fmt"
	"os"
	"syscall"
)

func verifyTmpfsMount(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return fmt.Errorf("statfs ephemeral directory %s: %w", dir, err)
	}
	flags := uint64(st.Flags) //nolint:gosec // statfs flags bitmask
	flagsValid := flags&stValid != 0
	if !flagsValid {
		if rawMountInfo, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
			if miFlags, ok := parseMountInfoFlags(string(rawMountInfo), dir); ok {
				flags = miFlags
				flagsValid = true
			}
		}
	}
	var sizeBytes uint64
	if st.Blocks > 0 && st.Bsize > 0 {
		sizeBytes = uint64(st.Blocks) * uint64(st.Bsize) //nolint:gosec // positive blocks and block size
	}
	var noNewPrivs, capBndKnown bool
	var capBnd uint64
	if rawStatus, err := os.ReadFile("/proc/self/status"); err == nil {
		noNewPrivs, capBnd, capBndKnown = parseProcStatusSecurity(string(rawStatus))
	}
	return validateTmpfsMount(dir, tmpfsMountState{
		fsType:           int64(st.Type),
		flags:            flags,
		flagsValid:       flagsValid,
		sizeBytes:        sizeBytes,
		noNewPrivs:       noNewPrivs,
		capBnd:           capBnd,
		capBndKnown:      capBndKnown,
		allowK8sEmptyDir: os.Getenv(EnvEphemeralTmpfsMode) == EphemeralTmpfsModeK8sEmptyDir,
	})
}
