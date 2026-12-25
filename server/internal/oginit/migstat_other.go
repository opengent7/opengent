//go:build !linux && !darwin

package oginit

import "os"

func statFileKeyFromInfo(os.FileInfo) (fileStatKey, bool) {
	return fileStatKey{}, false
}

func pathHasAccessACL(string) bool {
	return true
}
