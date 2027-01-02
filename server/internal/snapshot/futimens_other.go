//go:build !linux && !darwin

package snapshot

import (
	"os"
	"time"
)

func setFileMtime(root *os.Root, rel string, _ *os.File, mtime time.Time) error {
	if mtime.IsZero() {
		return nil
	}
	return root.Chtimes(rel, mtime, mtime)
}
