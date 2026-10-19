//nolint:gosec // Test subprocess is this test binary; file paths are isolated temporary fixtures.
package oginit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/snapshot"
)

func TestSnapshotUnpackChild(_ *testing.T) {
	if os.Getenv("OPENGENT_TEST_UNPACK_CHILD") != "1" {
		return
	}
	roots := snapshot.Roots{"home": os.Getenv("OPENGENT_TEST_UNPACK_ROOT")}
	r := &FrameReader{R: os.Stdin}
	var err error
	if os.Getenv("OPENGENT_TEST_UNPACK_RAW") == "1" {
		err = snapshot.UnpackTar(r, roots)
	} else {
		err = snapshot.Unpack(r, roots)
	}
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type failedStreamEnd struct{ err error }

func (r failedStreamEnd) Read([]byte) (int, error) { return 0, r.err }

func TestUnpackSubprocessRequiresVerifiedStreamEnd(t *testing.T) {
	for _, raw := range []bool{true, false} {
		name := "compressed"
		if raw {
			name = "raw"
		}
		t.Run(name, func(t *testing.T) {
			source, target := t.TempDir(), t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(source, "saved"), []byte("snapshot data"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(target, "current"), []byte("original data"), 0o600))
			var archive bytes.Buffer
			roots := snapshot.Roots{"home": source}
			if raw {
				require.NoError(t, snapshot.PackTar(&archive, roots))
			} else {
				require.NoError(t, snapshot.Pack(&archive, roots))
			}
			run := func(input io.Reader) error {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				exe, err := os.Executable()
				require.NoError(t, err)
				cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSnapshotUnpackChild$")
				cmd.Env = append(os.Environ(), "OPENGENT_TEST_UNPACK_CHILD=1", "OPENGENT_TEST_UNPACK_ROOT="+target)
				if raw {
					cmd.Env = append(cmd.Env, "OPENGENT_TEST_UNPACK_RAW=1")
				}
				return runFramedInput(cmd, input)
			}
			// All archive bytes arrived, but authentication/transport failed afterward.
			// A normal stdin copier would hide this failure behind EOF in the child.
			lateErr := errors.New("snapshot authentication failed")
			for range 3 {
				err := run(io.MultiReader(bytes.NewReader(archive.Bytes()), failedStreamEnd{lateErr}))
				require.ErrorIs(t, err, lateErr)
				data, readErr := os.ReadFile(filepath.Join(target, "current"))
				require.NoError(t, readErr)
				require.Equal(t, "original data", string(data))
				_, readErr = os.Stat(filepath.Join(target, "saved"))
				require.ErrorIs(t, readErr, os.ErrNotExist)
			}
			require.NoError(t, run(bytes.NewReader(archive.Bytes())))
			data, err := os.ReadFile(filepath.Join(target, "saved"))
			require.NoError(t, err)
			require.Equal(t, "snapshot data", string(data))
			_, err = os.Stat(filepath.Join(target, "current"))
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}
