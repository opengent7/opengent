package oginit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSelfCheck(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "pass and skip", true: "failure"}[fail], func(t *testing.T) {
			home := t.TempDir()
			checks := selfCheck(context.Background(), home, "t3", func(_ context.Context, bin string) ([]byte, error) {
				if bin == "claude" {
					return nil, exec.ErrNotFound
				}
				if bin == "codex" && fail {
					return nil, errors.New("secret stderr must never be reported")
				}
				return []byte("CLI 1.2.3\nsecret must never be reported"), nil
			})
			require.Equal(t, Check{Name: "t3", Status: "pass", Detail: "1.2.3"}, checks[0])
			require.Equal(t, map[bool]string{false: "pass", true: "fail"}[fail], checks[1].Status)
			require.Equal(t, "skip", checks[2].Status)
			require.Equal(t, "pass", checks[3].Status)
			entries, err := os.ReadDir(home)
			require.NoError(t, err)
			require.Empty(t, entries)
			for _, c := range checks {
				require.NotContains(t, c.Detail, "secret")
			}
		})
	}
	checks := selfCheck(context.Background(), filepath.Join(t.TempDir(), "missing"), "t3", func(context.Context, string) ([]byte, error) { return nil, exec.ErrNotFound })
	require.Equal(t, "fail", checks[0].Status)
	require.Equal(t, "fail", checks[3].Status)
}

func TestSelfCheckReportsRuntimeStatus(t *testing.T) {
	for _, running := range []bool{false, true} {
		s := &Server{Agent: &fakeAgent{}, Runtime: &fakeRuntime{running: running}, Logger: quiet}
		r := s.Handle(context.Background(), Request{Op: OpSelfCheck})
		require.True(t, r.OK)
		require.Equal(t, map[bool]string{false: "fail", true: "pass"}[running], r.Checks[len(r.Checks)-1].Status)
	}
}
