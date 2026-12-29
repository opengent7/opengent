package oginit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTokenDropFrameCodecBoundaryMatrix(t *testing.T) {
	t.Parallel()

	valid := TokenDropFrame{
		Version:     1,
		InstanceID:  "ins_01JPHASE1CTEST000000000001",
		PlacementID: "plm_01JPHASE1CTEST000000000001",
		RunID:       "op_01JPHASE1CTEST000000000001.1",
		Repair:      false,
		Token:       "ogi_secret_token_value_123456",
	}

	wire, err := EncodeTokenDropFrame(valid)
	if err != nil {
		t.Fatalf("EncodeTokenDropFrame valid: %v", err)
	}
	if len(wire) > MaxTokenDropFrameBytes || wire[len(wire)-1] != '\n' {
		t.Fatalf("unexpected wire len=%d", len(wire))
	}
	decoded, err := DecodeTokenDropFrame(wire)
	if err != nil {
		t.Fatalf("DecodeTokenDropFrame valid: %v", err)
	}
	if decoded != valid {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, valid)
	}

	baseLenFrame := TokenDropFrame{
		Version:     1,
		InstanceID:  "ins_1",
		PlacementID: "plm_1",
		RunID:       "run_1",
		Repair:      true,
		Token:       "ogi_1234",
	}
	baseWire, err := EncodeTokenDropFrame(baseLenFrame)
	if err != nil {
		t.Fatalf("base encode: %v", err)
	}
	padNeeded := MaxTokenDropFrameBytes - len(baseWire)
	if padNeeded > 0 {
		exact512 := baseLenFrame
		exact512.InstanceID += strings.Repeat("a", min(padNeeded, 100))
		rem := padNeeded - min(padNeeded, 100)
		exact512.PlacementID += strings.Repeat("b", min(rem, 100))
		rem -= min(rem, 100)
		exact512.RunID += strings.Repeat("c", min(rem, 100))
		rem -= min(rem, 100)
		exact512.Token += strings.Repeat("d", rem)
		w512, err := EncodeTokenDropFrame(exact512)
		if err != nil {
			t.Fatalf("exact 512 encode: %v", err)
		}
		if len(w512) != MaxTokenDropFrameBytes {
			t.Fatalf("exact 512 len = %d, want %d", len(w512), MaxTokenDropFrameBytes)
		}
		if _, err := DecodeTokenDropFrame(w512); err != nil {
			t.Fatalf("DecodeTokenDropFrame(512B): %v", err)
		}
		over513 := exact512
		over513.Token += "x"
		if _, err := EncodeTokenDropFrame(over513); !errors.Is(err, ErrTokenDropFrameTooLarge) {
			t.Fatalf("513B encode error = %v, want ErrTokenDropFrameTooLarge", err)
		}
	}

	badFrames := []struct {
		name    string
		raw     []byte
		wantErr error
	}{
		{"empty", nil, ErrTokenDropInvalidFrame},
		{"no newline", []byte(`{"v":1,"instance_id":"ins_1","placement_id":"plm_1","run_id":"r1","repair":false,"token":"ogi_123456"}`), ErrTokenDropInvalidFrame},
		{"oversize 513B", append(bytes.Repeat([]byte("a"), MaxTokenDropFrameBytes), '\n'), ErrTokenDropFrameTooLarge},
		{"embedded newline", []byte("{\"v\":1,\"instance_id\":\"ins_1\"}\n{\"extra\":1}\n"), ErrTokenDropInvalidFrame},
		{"embedded cr", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\"}\r\n"), ErrTokenDropInvalidFrame},
		{"unknown field", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\",\"extra\":true}\n"), ErrTokenDropInvalidFrame},
		{"trailing json", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\"}{}\n"), ErrTokenDropInvalidFrame},
		{"version 0", []byte("{\"v\":0,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\"}\n"), ErrTokenDropInvalidFrame},
		{"version 2", []byte("{\"v\":2,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\"}\n"), ErrTokenDropInvalidFrame},
		{"missing instance_id", []byte("{\"v\":1,\"instance_id\":\"\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\"}\n"), ErrTokenDropInvalidFrame},
		{"missing placement_id", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_123456\"}\n"), ErrTokenDropInvalidFrame},
		{"missing run_id", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"\",\"repair\":false,\"token\":\"ogi_123456\"}\n"), ErrTokenDropInvalidFrame},
		{"missing token", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"\"}\n"), ErrTokenDropInvalidFrame},
		{"bad token prefix", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"tok_123456\"}\n"), ErrTokenDropInvalidFrame},
		{"short token", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_12\"}\n"), ErrTokenDropInvalidFrame},
		{"token with space", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\",\"repair\":false,\"token\":\"ogi_bad token\"}\n"), ErrTokenDropInvalidFrame},
		{"control char in run_id", []byte("{\"v\":1,\"instance_id\":\"ins_1\",\"placement_id\":\"plm_1\",\"run_id\":\"r1\\u0000\",\"repair\":false,\"token\":\"ogi_123456\"}\n"), ErrTokenDropInvalidFrame},
	}
	for _, tc := range badFrames {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeTokenDropFrame(tc.raw); !errors.Is(err, tc.wantErr) {
				t.Fatalf("DecodeTokenDropFrame(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func newTestTokenDropEnv(t *testing.T) (stateDir, sockPath string) {
	t.Helper()
	base, err := os.MkdirTemp("", "ogtd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	stateDir = filepath.Join(base, "rt")
	if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath = filepath.Join(base, "td.sock")
	return stateDir, sockPath
}

func TestTokenDropServerPeerCredTmpfsAndClient(t *testing.T) {
	t.Parallel()

	stateDir, sockPath := newTestTokenDropEnv(t)
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lis.Close() }()

	var (
		mu             sync.Mutex
		curCred        = PeerCred{UID: 10050, GID: 10050, PID: 4242}
		curCredErr     error
		curTmpfsErr    error
		deliveredHooks []TokenDropFrame
	)
	srv := &TokenDropServer{
		PeerCred: func(net.Conn) (PeerCred, error) {
			mu.Lock()
			defer mu.Unlock()
			return curCred, curCredErr
		},
		AllowedUID:          10050,
		HasAllowedUID:       true,
		AllowedGID:          10050,
		RequireGID:          true,
		DenyUIDs:            []uint32{10001},
		RuntimeStateDir:     stateDir,
		RuntimeUID:          10002,
		RuntimeGID:          10002,
		ExpectedInstanceID:  "ins_td_1",
		ExpectedPlacementID: "plm_td_1",
		VerifyTmpfs: func(string, uint32, uint32) error {
			mu.Lock()
			defer mu.Unlock()
			return curTmpfsErr
		},
		OnDelivered: func(redacted TokenDropFrame) {
			mu.Lock()
			deliveredHooks = append(deliveredHooks, redacted)
			mu.Unlock()
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.ServeContext(ctx, lis) }()
	t.Cleanup(func() {
		cancel()
		_ = lis.Close()
		<-done
	})

	secretToken := "ogi_topsecret_coldboot_token_987654"
	frame := TokenDropFrame{
		Version:     1,
		InstanceID:  "ins_td_1",
		PlacementID: "plm_td_1",
		RunID:       "op_1.1",
		Repair:      false,
		Token:       secretToken,
	}

	if err := SendTokenDropUnix(ctx, sockPath, frame); err != nil {
		t.Fatalf("SendTokenDropUnix authorized: %v", err)
	}
	gotToken, err := os.ReadFile(filepath.Join(stateDir, "identity", TokenDropTokenFile))
	if err != nil {
		t.Fatalf("read written bootstrap-token: %v", err)
	}
	if string(gotToken) != secretToken {
		t.Fatalf("written token = %q, want %q", string(gotToken), secretToken)
	}
	info, err := os.Lstat(filepath.Join(stateDir, "identity", TokenDropTokenFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("bootstrap-token mode = %v, err = %v; want 0600", info, err)
	}
	mu.Lock()
	if len(deliveredHooks) != 1 || deliveredHooks[0].Token != "" || deliveredHooks[0].RunID != "op_1.1" {
		t.Fatalf("OnDelivered must pass redacted frame, got %+v", deliveredHooks)
	}
	mu.Unlock()

	wire, err := EncodeTokenDropFrame(TokenDropFrame{
		Version:     1,
		InstanceID:  "ins_td_1",
		PlacementID: "plm_td_1",
		RunID:       "op_1.2",
		Repair:      true,
		Token:       "ogi_client_cli_token_abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := RunTokenDropClient(ctx, sockPath, bytes.NewReader(wire), &stdout); err != nil {
		t.Fatalf("RunTokenDropClient: %v", err)
	}
	var cliResp TokenDropResponse
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &cliResp); err != nil || !cliResp.OK {
		t.Fatalf("RunTokenDropClient stdout = %q, err = %v", stdout.String(), err)
	}
	gotToken, err = os.ReadFile(filepath.Join(stateDir, "identity", TokenDropTokenFile))
	if err != nil || string(gotToken) != "ogi_client_cli_token_abcdef" {
		t.Fatalf("updated token = %q, err = %v", string(gotToken), err)
	}

	rejectCases := []struct {
		name     string
		setup    func()
		reqFrame TokenDropFrame
		wantCode string
	}{
		{
			name:     "agent uid denied",
			setup:    func() { curCred = PeerCred{UID: 10001, GID: 10050, PID: 10} },
			reqFrame: frame,
			wantCode: ErrCodeTokenDropUnauthorized,
		},
		{
			name:     "wrong gid denied",
			setup:    func() { curCred = PeerCred{UID: 10050, GID: 10001, PID: 10} },
			reqFrame: frame,
			wantCode: ErrCodeTokenDropUnauthorized,
		},
		{
			name:     "peercred error fail closed",
			setup:    func() { curCredErr = errors.New("so_peercred unavailable") },
			reqFrame: frame,
			wantCode: ErrCodeTokenDropUnauthorized,
		},
		{
			name:     "instance_id mismatch",
			setup:    func() {},
			reqFrame: TokenDropFrame{Version: 1, InstanceID: "ins_other", PlacementID: "plm_td_1", RunID: "op_2.1", Token: secretToken},
			wantCode: ErrCodeTokenDropInstanceMismatch,
		},
		{
			name:     "placement_id mismatch",
			setup:    func() {},
			reqFrame: TokenDropFrame{Version: 1, InstanceID: "ins_td_1", PlacementID: "plm_other", RunID: "op_2.2", Token: secretToken},
			wantCode: ErrCodeTokenDropPlacementMismatch,
		},
		{
			name:     "tmpfs verification failed",
			setup:    func() { curTmpfsErr = errors.New("not tmpfs") },
			reqFrame: frame,
			wantCode: ErrCodeTokenDropUnsafeMount,
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			curCred = PeerCred{UID: 10050, GID: 10050, PID: 4242}
			curCredErr = nil
			curTmpfsErr = nil
			tc.setup()
			mu.Unlock()

			err := SendTokenDropUnix(ctx, sockPath, tc.reqFrame)
			if err == nil {
				t.Fatalf("expected error containing %s, got nil", tc.wantCode)
			}
			if !strings.Contains(err.Error(), tc.wantCode) {
				t.Fatalf("err = %v, want code %s", err, tc.wantCode)
			}
			if strings.Contains(err.Error(), secretToken) {
				t.Fatalf("error leaked plaintext bootstrap token: %v", err)
			}
		})
	}

	mu.Lock()
	curCred = PeerCred{UID: 10050, GID: 10050, PID: 4242}
	curCredErr = nil
	curTmpfsErr = nil
	mu.Unlock()

	t.Run("symlink target rejected", func(t *testing.T) {
		tokPath := filepath.Join(stateDir, "identity", TokenDropTokenFile)
		_ = os.Remove(tokPath)
		outside := filepath.Join(t.TempDir(), "escape")
		if err := os.Symlink(outside, tokPath); err != nil {
			t.Fatal(err)
		}
		err := SendTokenDropUnix(ctx, sockPath, frame)
		if err == nil || !strings.Contains(err.Error(), ErrCodeTokenDropUnsafeMount) {
			t.Fatalf("symlink bootstrap-token err = %v, want %s", err, ErrCodeTokenDropUnsafeMount)
		}
		if _, statErr := os.Stat(outside); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("symlink escape target was written: %v", statErr)
		}
		_ = os.Remove(tokPath)
	})

	t.Run("concurrent deliveries serialized safely", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := range 8 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				f := frame
				f.RunID = fmt.Sprintf("op_conc.%d", idx)
				f.Token = fmt.Sprintf("ogi_concurrent_token_%02d", idx)
				errs <- SendTokenDropUnix(ctx, sockPath, f)
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent SendTokenDropUnix error: %v", err)
			}
		}
		raw, err := os.ReadFile(filepath.Join(stateDir, "identity", TokenDropTokenFile))
		if err != nil || !strings.HasPrefix(string(raw), "ogi_concurrent_token_") {
			t.Fatalf("unexpected final token after concurrent writes: %q, %v", string(raw), err)
		}
	})

	t.Run("hard link bootstrap-token rejected", func(t *testing.T) {
		tokPath := filepath.Join(stateDir, "identity", TokenDropTokenFile)
		_ = os.Remove(tokPath)
		otherPath := filepath.Join(stateDir, "identity", "hardlink-peer")
		if err := os.WriteFile(otherPath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(otherPath, tokPath); err != nil {
			t.Fatal(err)
		}
		err := SendTokenDropUnix(ctx, sockPath, frame)
		if err == nil || !strings.Contains(err.Error(), ErrCodeTokenDropUnsafeMount) {
			t.Fatalf("hard link bootstrap-token err = %v, want %s", err, ErrCodeTokenDropUnsafeMount)
		}
		_ = os.Remove(tokPath)
		_ = os.Remove(otherPath)
	})

	t.Run("identity special mode bits rejected", func(t *testing.T) {
		idDir := filepath.Join(stateDir, "identity")
		if err := os.Chmod(idDir, 0o700|os.ModeSticky); err != nil { //nolint:gosec // G302: test intentionally sets sticky bit on directory to verify fail-closed rejection
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(idDir, 0o700) }) //nolint:gosec // G302: restore directory mode after test
		err := SendTokenDropUnix(ctx, sockPath, frame)
		if err == nil || !strings.Contains(err.Error(), ErrCodeTokenDropUnsafeMount) {
			t.Fatalf("sticky identity dir err = %v, want %s", err, ErrCodeTokenDropUnsafeMount)
		}
		if err := os.Chmod(idDir, 0o700); err != nil { //nolint:gosec // G302: restore directory mode for subsequent subtests
			t.Fatal(err)
		}
	})

	t.Run("custom tmpfs verifier secret echo redacted", func(t *testing.T) {
		mu.Lock()
		curTmpfsErr = errors.New("verify failed with secret " + secretToken)
		mu.Unlock()
		err := SendTokenDropUnix(ctx, sockPath, frame)
		mu.Lock()
		curTmpfsErr = nil
		mu.Unlock()
		if err == nil || !strings.Contains(err.Error(), ErrCodeTokenDropUnsafeMount) {
			t.Fatalf("expected unsafe mount error, got %v", err)
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("server response leaked bootstrap token: %v", err)
		}
	})

	t.Run("unset expected placement fails closed", func(t *testing.T) {
		unboundState, unboundSock := newTestTokenDropEnv(t)
		uLis, err := net.Listen("unix", unboundSock)
		if err != nil {
			t.Fatal(err)
		}
		uSrv := &TokenDropServer{
			PeerCred:           func(net.Conn) (PeerCred, error) { return PeerCred{UID: 10050, GID: 10050, PID: 9}, nil },
			AllowedUID:         10050,
			HasAllowedUID:      true,
			RuntimeStateDir:    unboundState,
			ExpectedInstanceID: "ins_td_1",
			VerifyTmpfs:        func(string, uint32, uint32) error { return nil },
		}
		uCtx, uCancel := context.WithCancel(t.Context())
		uDone := make(chan error, 1)
		go func() { uDone <- uSrv.ServeContext(uCtx, uLis) }()
		t.Cleanup(func() {
			uCancel()
			_ = uLis.Close()
			<-uDone
		})
		if err := SendTokenDropUnix(uCtx, unboundSock, frame); err == nil || !strings.Contains(err.Error(), ErrCodeTokenDropPlacementMismatch) {
			t.Fatalf("unset expected placement err = %v, want %s", err, ErrCodeTokenDropPlacementMismatch)
		}
	})

	t.Run("oversize raw frame rejected on wire", func(t *testing.T) {
		conn, err := net.DialTimeout("unix", sockPath, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write(append(bytes.Repeat([]byte("x"), MaxTokenDropFrameBytes+5), '\n'))
		var resp TokenDropResponse
		if err := json.NewDecoder(conn).Decode(&resp); err != nil {
			t.Fatalf("decode oversize response: %v", err)
		}
		if resp.OK || resp.ErrorCode != ErrCodeTokenDropFrameTooLarge {
			t.Fatalf("oversize response = %+v, want %s", resp, ErrCodeTokenDropFrameTooLarge)
		}
	})
}
