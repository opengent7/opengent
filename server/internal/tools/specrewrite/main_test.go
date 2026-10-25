package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunRejectsEmptyDocument(t *testing.T) {
	for _, content := range []string{"", "# comment only\n"} {
		t.Run(content, func(t *testing.T) {
			dir := t.TempDir()
			in, out := filepath.Join(dir, "input.yaml"), filepath.Join(dir, "output.yaml")
			require.NoError(t, os.WriteFile(in, []byte(content), 0o600))
			require.ErrorContains(t, run(in, out), "empty document")
			_, err := os.Stat(out)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}
