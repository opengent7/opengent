package oginit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCopyProcessOutputBadConditions10kLines1MBLineAndSlowWriter(t *testing.T) {
	t.Parallel()
	t.Run("10k lines with secret redaction and exact visible output", func(t *testing.T) {
		var in bytes.Buffer
		wantVisible := 0
		for i := range 10_000 {
			switch i % 25 {
			case 0:
				fmt.Fprintf(&in, "line %05d TOKEN=abc\n", i)
			case 5:
				fmt.Fprintf(&in, "line %05d Pairing code\n", i)
			case 10:
				fmt.Fprintf(&in, "line %05d credential:xyz\n", i)
			case 15:
				fmt.Fprintf(&in, "line %05d SeCrEt value\n", i)
			case 20:
				fmt.Fprintf(&in, "line %05d password=123\n", i)
			default:
				fmt.Fprintf(&in, "line %05d ok\n", i)
				wantVisible++
			}
		}

		ring := NewLogRing(LogRingLines, LogLineMax)
		var out bytes.Buffer
		p := NewProc("t3", Tee(&out, ring), quiet)
		abort := make(chan struct{})
		defer close(abort)
		pw := &procAbortWriter{proc: p, abort: abort}
		err := copyProcessOutput(bytes.NewReader(in.Bytes()), pw, dropSecretLine)
		require.NoError(t, err)
		require.NoError(t, pw.Close())

		gotLines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		require.Len(t, gotLines, wantVisible)
		require.NotContains(t, out.String(), "TOKEN=")
		require.NotContains(t, out.String(), "Pairing")
		require.NotContains(t, out.String(), "credential:")
		require.NotContains(t, out.String(), "SeCrEt")
		require.NotContains(t, out.String(), "password=")

		tail, truncated := ring.Tail(100)
		require.True(t, truncated)
		require.Len(t, tail, 100)
		require.Equal(t, "line 09999 ok", tail[len(tail)-1])
	})

	t.Run("huge single 1MB line without newline succeeds and ring truncates cleanly", func(t *testing.T) {
		huge := strings.Repeat("a", 1024*1024)
		ring := NewLogRing(16, LogLineMax)
		var out bytes.Buffer
		p := NewProc("t3", Tee(&out, ring), quiet)
		abort := make(chan struct{})
		defer close(abort)
		pw := &procAbortWriter{proc: p, abort: abort}
		err := copyProcessOutput(strings.NewReader(huge), pw, dropSecretLine)
		require.NoError(t, err)
		require.NoError(t, pw.Close())
		require.Equal(t, huge+"\n", out.String())

		tail, _ := ring.Tail(10)
		require.Len(t, tail, 1)
		require.True(t, strings.HasSuffix(tail[0], LogLineCut))
	})

	t.Run("line exceeding 1MB returns ErrTooLong and drains pipe", func(t *testing.T) {
		r := strings.NewReader("prefix\n" + strings.Repeat("b", 1024*1024+1) + "\ntrailing\n")
		var out bytes.Buffer
		err := copyProcessOutput(r, &out, dropSecretLine)
		require.ErrorIs(t, err, bufio.ErrTooLong)
		require.Zero(t, r.Len())
		require.Equal(t, "prefix\n", out.String())
	})

	t.Run("dropSecretLine matches regex parity on ASCII and Unicode edge cases", func(t *testing.T) {
		cases := []string{
			"",
			"normal log line 12345",
			"Listening on 127.0.0.1:3773",
			"token=1",
			"TOKEN=1",
			"myPairKey",
			"CREDENTIAL_ID",
			"superSecret",
			"PaSsWoRd",
			"to\u212Aen=1",
			"\u017Fecret=1",
			"正常中文日志 ✓ no match",
			"中文日志 secret ✓",
		}
		for _, tc := range cases {
			want := secretLine.MatchString(tc)
			require.Equal(t, want, dropSecretLine(tc), "dropSecretLine(%q)", tc)
			require.Equal(t, want, dropSecretLineBytes([]byte(tc)), "dropSecretLineBytes(%q)", tc)
		}
	})

	t.Run("slow subscriber abort and closed writer clean shutdown without goroutine leaks", func(t *testing.T) {
		beforeG := runtime.NumGoroutine()

		writeErr := errors.New("subscriber closed")
		p := NewProc("t3", failingProcessOutput{err: writeErr}, quiet)
		abort := make(chan struct{})
		pw := &procAbortWriter{proc: p, abort: abort}
		input := strings.NewReader("line1\n" + strings.Repeat("line2\n", 1000))
		err := copyProcessOutput(input, pw, dropSecretLine)
		require.ErrorIs(t, err, writeErr)
		require.NoError(t, pw.Close())
		close(abort)
		require.Zero(t, input.Len())

		unblock := make(chan struct{})
		bw := &countingBlockingWriter{release: unblock}
		p2 := NewProc("t3", bw, quiet)
		abort2 := make(chan struct{})
		pw2 := &procAbortWriter{proc: p2, abort: abort2}
		go func() {
			time.Sleep(25 * time.Millisecond)
			close(abort2)
		}()
		pr, pipeW := io.Pipe()
		go func() {
			_, _ = io.WriteString(pipeW, "first line\nsecond line\n")
			_ = pipeW.Close()
		}()
		err = copyProcessOutput(pr, pw2, dropSecretLine)
		require.ErrorIs(t, err, errDrainProcessOutputTimedOut)
		require.NoError(t, pw2.Close())
		close(unblock)

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && runtime.NumGoroutine() > beforeG+1 {
			time.Sleep(5 * time.Millisecond)
		}
		require.LessOrEqual(t, runtime.NumGoroutine(), beforeG+1)
	})
}

func TestSelfCheckConcurrentDeterministicOrderAndCancel(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	t0 := time.Now()
	checks := selfCheck(context.Background(), home, "t3", func(ctx context.Context, bin string) ([]byte, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		timer := time.NewTimer(60 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
		return []byte(bin + " 1.2.3\n"), nil
	})
	elapsed := time.Since(t0)

	wantNames := []string{"t3", "codex", "claude", "home_writable", "opencode", "pi", "antigravity", "capability_adapters"}
	require.Len(t, checks, len(wantNames))
	for i, name := range wantNames {
		require.Equal(t, name, checks[i].Name, "check index %d", i)
		require.Equal(t, "pass", checks[i].Status, "check %s", name)
	}
	require.GreaterOrEqual(t, maxInFlight.Load(), int32(2), "CLI checks must execute concurrently")
	require.Less(t, elapsed, 240*time.Millisecond, "concurrent 6x60ms selfcheck should finish well under serial 360ms")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceled := selfCheck(ctx, home, "t3", func(ctx context.Context, _ string) ([]byte, error) {
		return nil, ctx.Err()
	})
	for _, idx := range []int{0, 1, 2, 4, 5, 6} {
		require.Equal(t, "fail", canceled[idx].Status)
	}
}

func TestACPInstallConcurrentPlatformPackCancelsOnIntegrityFailure(t *testing.T) {
	t.Parallel()
	mainBytes := []byte("main-pkg")
	plat0Bytes := []byte("plat-0-pkg")
	plat1Bytes := []byte("plat-1-pkg")
	sumOf := func(b []byte) string {
		s := sha512.Sum512(b)
		return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
	}

	var inFlight, maxInFlight atomic.Int32
	var canceledSlow atomic.Bool
	run := func(ctx context.Context, _ string, name string, args ...string) error {
		if name != "npm" || args[0] != "pack" {
			return nil
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		spec := args[1]
		dest := argAfter(args, "--pack-destination")
		switch {
		case strings.Contains(spec, "plat-0"):
			time.Sleep(15 * time.Millisecond)
			return os.WriteFile(filepath.Join(dest, "plat0.tgz"), []byte("corrupted"), 0o600)
		case strings.Contains(spec, "plat-1"):
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				canceledSlow.Store(true)
				return ctx.Err()
			case <-timer.C:
				return os.WriteFile(filepath.Join(dest, "plat1.tgz"), plat1Bytes, 0o600)
			}
		default:
			time.Sleep(15 * time.Millisecond)
			return os.WriteFile(filepath.Join(dest, "main.tgz"), mainBytes, 0o600)
		}
	}

	installer := &ACPInstaller{Root: t.TempDir(), Run: run}
	in := ACPInstall{
		Key:       "multi-plat",
		Version:   "1.0.0",
		Bin:       "cli",
		NPM:       "@acme/cli@1.0.0",
		Integrity: sumOf(mainBytes),
		Registry:  "https://registry.npmjs.org/",
		PlatformPackages: []ACPPlatformNPM{
			{NPM: "@acme/cli-plat-0@1.0.0", Integrity: sumOf(plat0Bytes)},
			{NPM: "@acme/cli-plat-1@1.0.0", Integrity: sumOf(plat1Bytes)},
		},
	}
	t0 := time.Now()
	_, err := installer.Install(context.Background(), in)
	elapsed := time.Since(t0)
	require.Error(t, err)
	require.Contains(t, err.Error(), "integrity mismatch")
	require.GreaterOrEqual(t, maxInFlight.Load(), int32(2))
	require.True(t, canceledSlow.Load(), "slow sibling npm pack must be canceled on integrity failure")
	require.Less(t, elapsed, 500*time.Millisecond)
}

func TestCopyProcessOutputFlushesCompletedLineBeforePartialLineBlocks(t *testing.T) {
	t.Parallel()
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()

	gotCh := make(chan string, 4)
	w := funcWriter(func(b []byte) (int, error) {
		gotCh <- string(b)
		return len(b), nil
	})
	done := make(chan error, 1)
	go func() {
		done <- copyProcessOutput(pr, w, dropSecretLine)
	}()

	_, err := io.WriteString(pw, "ready\npartial")
	require.NoError(t, err)

	select {
	case chunk := <-gotCh:
		require.Equal(t, "ready\n", chunk)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("completed line stayed buffered behind partial line without newline")
	}

	_, err = io.WriteString(pw, "-rest\n")
	require.NoError(t, err)
	require.NoError(t, pw.Close())

	select {
	case chunk := <-gotCh:
		require.Equal(t, "partial-rest\n", chunk)
	case <-time.After(200 * time.Millisecond):
		t.Fatal("second completed line was not flushed")
	}
	require.NoError(t, <-done)
}

type funcWriter func([]byte) (int, error)

func (f funcWriter) Write(b []byte) (int, error) { return f(b) }

func TestACPInstallPreservesIntegrityErrorOverSiblingExitError(t *testing.T) {
	t.Parallel()
	mainBytes := []byte("main-pkg")
	platBytes := []byte("plat-pkg")
	sumOf := func(b []byte) string {
		s := sha512.Sum512(b)
		return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
	}

	var siblingSawExitErr atomic.Bool
	run := func(ctx context.Context, _ string, name string, args ...string) error {
		if name != "npm" || args[0] != "pack" {
			return nil
		}
		spec := args[1]
		dest := argAfter(args, "--pack-destination")
		if strings.Contains(spec, "plat-0") {
			time.Sleep(20 * time.Millisecond)
			return os.WriteFile(filepath.Join(dest, "plat0.tgz"), []byte("tampered"), 0o600)
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "sleep 30")
		err := cmd.Run()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			siblingSawExitErr.Store(true)
		}
		return commandError(name, args, err)
	}

	installer := &ACPInstaller{Root: t.TempDir(), Run: run}
	in := ACPInstall{
		Key:       "multi-plat-exiterr",
		Version:   "1.0.0",
		Bin:       "cli",
		NPM:       "@acme/cli@1.0.0",
		Integrity: sumOf(mainBytes),
		Registry:  "https://registry.npmjs.org/",
		PlatformPackages: []ACPPlatformNPM{
			{NPM: "@acme/cli-plat-0@1.0.0", Integrity: sumOf(platBytes)},
		},
	}
	_, err := installer.Install(context.Background(), in)
	require.Error(t, err)
	require.Contains(t, err.Error(), "integrity mismatch")
	require.NotContains(t, err.Error(), "killed")
	require.True(t, siblingSawExitErr.Load(), "index 0 sibling must have terminated via *exec.ExitError")
}
