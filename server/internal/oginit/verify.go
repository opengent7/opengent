package oginit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	EgressProfileDefault  = "default"
	EgressProfileHermetic = "hermetic"

	defaultVerifyTimeoutSec = 300
	maxVerifyTimeoutSec     = 1800
	maxVerifyLogBytes       = 16 << 20 // 16 MiB cap on instance-local log file
	maxVerifyArgs           = 64
)

// VerifyRequest declares a bounded, declarative verification recipe executed inside
// the instance as the unprivileged agent user (D-144 R2/R4).
type VerifyRequest struct {
	RecipeID       string   `json:"recipe_id"`
	Workdir        string   `json:"workdir,omitempty"`
	Command        []string `json:"command"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	MaxMemoryMB    int      `json:"max_memory_mb,omitempty"`
	EgressProfile  string   `json:"egress_profile,omitempty"`
}

// VerifyResult carries STRICTLY metadata back to the control plane (D-144 R2).
// Raw stdout/stderr MUST stay inside the instance volume at LogPath and never cross init.sock.
type VerifyResult struct {
	RecipeID      string `json:"recipe_id"`
	RecipeDigest  string `json:"recipe_digest"`
	ExitCode      int    `json:"exit_code"`
	DurationMS    int64  `json:"duration_ms"`
	PassedCount   int    `json:"passed_count"`
	FailedCount   int    `json:"failed_count"`
	SkippedCount  int    `json:"skipped_count"`
	TimedOut      bool   `json:"timed_out,omitempty"`
	EgressProfile string `json:"egress_profile"`
	LogPath       string `json:"log_path"`
	LogTruncated  bool   `json:"log_truncated,omitempty"`
}

// VerifyRunner is optionally implemented by oginit.Agent implementations that support OpRunVerify.
type VerifyRunner interface {
	RunVerify(ctx context.Context, req VerifyRequest) (*VerifyResult, error)
}

// VerifyRunnerWithEnv extends VerifyRunner with allowlisted internal loopback routing env
// (e.g., T3 address and loopback model proxy URL/placeholder) for platform Gate B recipes.
type VerifyRunnerWithEnv interface {
	RunVerifyWithEnv(ctx context.Context, req VerifyRequest, extraEnv map[string]string) (*VerifyResult, error)
}

var allowedVerifyExtraEnv = map[string]bool{
	"OPENGENT_T3_ADDR":             true,
	"OPENGENT_MODEL_GATEWAY_URL":   true,
	"OPENGENT_MODEL_GATEWAY_TOKEN": true,
	"OPENGENT_EVAL_MODEL":          true,
	"OPENGENT_EVAL_ROUTE_GROUP":    true,
	"OPENGENT_EVAL_AGENT_VERSION":  true,
}

func allowedVerifyEnvEntry(k, v string) bool {
	if v == "" || strings.ContainsRune(v, 0) {
		return false
	}
	if allowedVerifyExtraEnv[k] {
		return true
	}
	// Non-secret Arm-pinned agent package home path (/opt/opengent/agents/<agent>/<ver>)
	// so headless CLI wrappers (/opt/opengent/bin/claude, codex, ...) select the Arm version.
	if strings.HasPrefix(k, AgentHomeEnvPrefix) &&
		strings.HasPrefix(v, "/opt/opengent/agents/") &&
		!strings.Contains(v, "..") &&
		!strings.ContainsAny(v, "\r\n") {
		return true
	}
	return false
}

var recipeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CanonicalVerifyDigest returns the deterministic SHA-256 digest of a verification recipe.
func CanonicalVerifyDigest(req VerifyRequest) string {
	profile := req.EgressProfile
	if profile == "" {
		profile = EgressProfileDefault
	}
	payload, _ := json.Marshal(struct {
		RecipeID      string   `json:"recipe_id"`
		Workdir       string   `json:"workdir"`
		Command       []string `json:"command"`
		EgressProfile string   `json:"egress_profile"`
	}{
		RecipeID:      req.RecipeID,
		Workdir:       path.Clean(req.Workdir),
		Command:       req.Command,
		EgressProfile: profile,
	})
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ValidateVerifyRequest checks recipe bounds, safe relative workdir, and egress profile enum.
func ValidateVerifyRequest(req VerifyRequest) error {
	if !recipeIDPattern.MatchString(req.RecipeID) {
		return fmt.Errorf("invalid verify recipe_id %q", req.RecipeID)
	}
	if len(req.Command) == 0 || len(req.Command) > maxVerifyArgs {
		return fmt.Errorf("verify command must have between 1 and %d elements", maxVerifyArgs)
	}
	for i, arg := range req.Command {
		if (i == 0 && strings.TrimSpace(arg) == "") || strings.ContainsRune(arg, 0) || len(arg) > 4096 {
			return fmt.Errorf("invalid verify command argument at index %d", i)
		}
	}
	if req.Workdir != "" {
		clean := path.Clean(req.Workdir)
		if path.IsAbs(req.Workdir) || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsRune(req.Workdir, 0) {
			return fmt.Errorf("verify workdir %q must be a safe relative path inside workspace", req.Workdir)
		}
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > maxVerifyTimeoutSec {
		return fmt.Errorf("verify timeout_seconds must be between 0 and %d", maxVerifyTimeoutSec)
	}
	if req.MaxMemoryMB < 0 || req.MaxMemoryMB > 65536 {
		return errors.New("verify max_memory_mb out of bounds")
	}
	switch req.EgressProfile {
	case "", EgressProfileDefault, EgressProfileHermetic:
	default:
		return fmt.Errorf("unsupported verify egress_profile %q", req.EgressProfile)
	}
	return nil
}

// PrePRGateConfig models R3 optional /opt/opengent/bin Pre-PR gate switch (off by default).
type PrePRGateConfig struct {
	Enabled        bool   `json:"enabled"`
	VerifyCommand  string `json:"verify_command,omitempty"`
	HermeticEgress bool   `json:"hermetic_egress,omitempty"`
}

// RenderPrePRGateEnv builds the non-secret environment variables for /opt/opengent/bin
// pre-PR gate wrappers; returns nil when disabled (default off per D-144 R3).
func RenderPrePRGateEnv(cfg PrePRGateConfig) map[string]string {
	if !cfg.Enabled {
		return nil
	}
	env := map[string]string{
		"OPENGENT_PRE_PR_GATE": "1",
	}
	if cmd := strings.TrimSpace(cfg.VerifyCommand); cmd != "" {
		env["OPENGENT_PRE_PR_VERIFY_CMD"] = cmd
	}
	if cfg.HermeticEgress {
		env["OPENGENT_PRE_PR_HERMETIC"] = "1"
	}
	return env
}

type runVerifySubcommandInput struct {
	Request  VerifyRequest     `json:"request"`
	ExtraEnv map[string]string `json:"extra_env,omitempty"`
}

func (a *AgentExec) verifyWorkspace() string {
	if a.Workspace != "" {
		return a.Workspace
	}
	if a.Home != "" {
		return a.Home
	}
	return "/workspace"
}

// RunVerifyFromStdin executes the internal "og-init run-verify" subcommand already running
// as the unprivileged agent UID/GID (required in hardened containers without CAP_DAC_OVERRIDE
// so .opengent/verify and workspace paths are accessed natively as agent:agent).
func RunVerifyFromStdin(ctx context.Context, workspace string) error {
	var in runVerifySubcommandInput
	if err := json.NewDecoder(io.LimitReader(os.Stdin, MaxRequestBytes)).Decode(&in); err != nil {
		return fmt.Errorf("decode verify request: %w", err)
	}
	res, err := runVerifyDirect(ctx, workspace, os.Environ(), in.Request, in.ExtraEnv, 0, 0)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}

// RunVerify executes a declarative verification recipe inside the instance workspace as the
// agent user, keeping raw output strictly in an instance-local log file and returning metadata only.
func (a *AgentExec) RunVerify(ctx context.Context, req VerifyRequest) (*VerifyResult, error) {
	return a.RunVerifyWithEnv(ctx, req, nil)
}

// RunVerifyWithEnv executes a declarative verification recipe with allowlisted internal
// loopback routing variables (never logged or echoed in VerifyResult).
func (a *AgentExec) RunVerifyWithEnv(ctx context.Context, req VerifyRequest, extraEnv map[string]string) (*VerifyResult, error) {
	if err := ValidateVerifyRequest(req); err != nil {
		return nil, err
	}
	filtered := make(map[string]string, len(extraEnv))
	for k, v := range extraEnv {
		if allowedVerifyEnvEntry(k, v) {
			filtered[k] = v
		}
	}
	if a.Self != "" && (a.UID != 0 || a.GID != 0) {
		payload, err := json.Marshal(runVerifySubcommandInput{Request: req, ExtraEnv: filtered})
		if err != nil {
			return nil, fmt.Errorf("encode verify request: %w", err)
		}
		timeout := time.Duration(req.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = defaultVerifyTimeoutSec * time.Second
		}
		// Give the re-execed helper a small grace margin past the inner command timeout so it can
		// flush the VerifyResult JSON (including TimedOut=true) cleanly on timeout.
		out, err := a.runFor(ctx, timeout+10*time.Second, payload, a.Self, "run-verify")
		if err != nil {
			return nil, err
		}
		var res VerifyResult
		if err := json.Unmarshal(out, &res); err != nil {
			return nil, fmt.Errorf("decode verify result: %w", err)
		}
		return &res, nil
	}
	return runVerifyDirect(ctx, a.verifyWorkspace(), a.baseEnv(), req, filtered, a.UID, a.GID)
}

func runVerifyDirect(
	ctx context.Context,
	workspace string,
	baseEnv []string,
	req VerifyRequest,
	extraEnv map[string]string,
	uid, gid uint32,
) (*VerifyResult, error) {
	if err := ValidateVerifyRequest(req); err != nil {
		return nil, err
	}
	if workspace == "" {
		workspace = "/workspace"
	}
	workdir, err := resolveContainedWorkdir(workspace, req.Workdir)
	if err != nil {
		return nil, err
	}
	profile := req.EgressProfile
	if profile == "" {
		profile = EgressProfileDefault
	}
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultVerifyTimeoutSec * time.Second
	}

	logDir := filepath.Join(workspace, ".opengent", "verify")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("create verify log dir: %w", err)
	}
	logPath := filepath.Join(logDir, fmt.Sprintf("%s-%d.log", req.RecipeID, time.Now().UTC().UnixNano()))
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // controlled path under workspace
	if err != nil {
		return nil, fmt.Errorf("open verify log file: %w", err)
	}
	defer func() { _ = logFile.Close() }()

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, req.Command[0], req.Command[1:]...) //nolint:gosec // bounded declarative recipe executed as agent user
	cmd.Dir = workdir
	env := append([]string(nil), baseEnv...)
	env = append(env, "OPENGENT_VERIFY_RECIPE_ID="+req.RecipeID, "OPENGENT_EGRESS_PROFILE="+profile)
	for k, v := range extraEnv {
		if allowedVerifyEnvEntry(k, v) {
			env = append(env, k+"="+v)
		}
	}
	if profile == EgressProfileHermetic {
		// D-144 R4: Temporary hermetic egress blocks all outbound HTTP(S) proxy traffic fail-closed.
		env = append(env,
			"HTTP_PROXY=http://127.0.0.1:9",
			"HTTPS_PROXY=http://127.0.0.1:9",
			"http_proxy=http://127.0.0.1:9",
			"https_proxy=http://127.0.0.1:9",
			"NO_PROXY=127.0.0.1,localhost",
			"no_proxy=127.0.0.1,localhost",
		)
	}
	cmd.Env = env
	if uid != 0 || gid != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}},
			Setpgid:    true,
		}
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	lw := &boundedLogWriter{w: logFile, limit: maxVerifyLogBytes}
	var parseBuf bytes.Buffer
	mw := io.MultiWriter(lw, &boundedBufferWriter{buf: &parseBuf, limit: 2 << 20})
	cmd.Stdout = mw
	cmd.Stderr = lw

	start := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(start)

	exitCode := 0
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if timedOut {
			exitCode = 124
		} else {
			exitCode = 127
		}
	}

	passed, failed, skipped := parseVerifyCounts(parseBuf.Bytes(), exitCode)
	return &VerifyResult{
		RecipeID:      req.RecipeID,
		RecipeDigest:  CanonicalVerifyDigest(req),
		ExitCode:      exitCode,
		DurationMS:    elapsed.Milliseconds(),
		PassedCount:   passed,
		FailedCount:   failed,
		SkippedCount:  skipped,
		TimedOut:      timedOut,
		EgressProfile: profile,
		LogPath:       logPath,
		LogTruncated:  lw.truncated,
	}, nil
}

type boundedLogWriter struct {
	w         io.Writer
	limit     int64
	written   int64
	truncated bool
}

func (b *boundedLogWriter) Write(p []byte) (int, error) {
	rem := b.limit - b.written
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	n := int64(len(p))
	if n > rem {
		p = p[:rem]
		b.truncated = true
	}
	wn, err := b.w.Write(p)
	b.written += int64(wn)
	if err != nil {
		return wn, err
	}
	return int(n), nil
}

type boundedBufferWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (b *boundedBufferWriter) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

// parseVerifyCounts extracts test pass/fail/skip counts from `go test -json` streams when
// present, falling back to 1 pass or 1 fail from the process exit code (metadata only).
func parseVerifyCounts(stdout []byte, exitCode int) (passed, failed, skipped int) {
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	sawJSONTest := false
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Test == "" {
			continue
		}
		sawJSONTest = true
		switch ev.Action {
		case "pass":
			passed++
		case "fail":
			failed++
		case "skip":
			skipped++
		}
	}
	if sawJSONTest {
		return passed, failed, skipped
	}
	if exitCode == 0 {
		return 1, 0, 0
	}
	return 0, 1, 0
}

// resolveContainedWorkdir 解析 workspace 与相对 workdir 的真实符号链接路径，防止工作区内符号链接将验证命令工作目录逃逸到工作区外。
func resolveContainedWorkdir(workspace, relWorkdir string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("resolve verify workspace: %w", err)
	}
	if relWorkdir == "" || relWorkdir == "." {
		return realRoot, nil
	}
	candidate := filepath.Join(realRoot, filepath.FromSlash(path.Clean(relWorkdir)))
	realDir, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve verify workdir: %w", err)
	}
	rel, err := filepath.Rel(realRoot, realDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("verify workdir resolves outside workspace")
	}
	info, err := os.Stat(realDir)
	if err != nil || !info.IsDir() {
		return "", errors.New("verify workdir must be an existing directory inside workspace")
	}
	return realDir, nil
}
