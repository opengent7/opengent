package oginit

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/snapshot"
)

// root 无 CAP_DAC_OVERRIDE 无法访问 agent 的 0700 家目录，须以 agent 身份重入子命令。
type AgentExec struct {
	UID, GID  uint32
	Home      string
	Workspace string
	T3Home    string
	T3Bin     string
	Self      string
	Port      int
}

// 适配器部分失败：冷启动可继续拉起 T3，热同步须返回错误触发重试。
type CapabilityApplyError struct {
	Failures []string
}

// 仅含适配器失败摘要，严禁包含同步计划正文。
func (e *CapabilityApplyError) Error() string {
	return "capability apply failed: " + strings.Join(e.Failures, "; ")
}

func (a *AgentExec) baseEnv() []string {
	return []string{
		"HOME=" + a.Home, "USER=agent", "LOGNAME=agent", "T3CODE_HOME=" + a.T3Home, "LANG=C.UTF-8",
		// /opt/opengent/bin 必须在最前，确保平台包装脚本（拦截个人订阅登录）优先于原始 CLI。
		"PATH=/opt/opengent/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
}

// T3 只监听回环；密钥只经环境变量传入，不出现在进程参数里。
func (a *AgentExec) RuntimeSpec(env map[string]string) ProcSpec {
	e := a.baseEnv()
	for k, v := range env {
		e = append(e, k+"="+v)
	}
	// curl 等出于 httpoxy 防护在明文 HTTP 仅读小写 http_proxy，镜像小写防绕过出站代理。
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := env[k]; v != "" {
			e = append(e, strings.ToLower(k)+"="+v)
		}
	}
	// 追加在平台变量后（exec 同名取最后一个）防覆盖；禁自签配对凭据并由 dropSecretLine 兜底。
	// 容器禁建 userns 致 Chrome 沙箱不可用，由容器本身提供隔离边界。
	e = append(e, "T3CODE_SERVER_BROWSER_SANDBOX=0")
	e = append(e, "T3CODE_OPENGENT_PLATFORM=1")
	return ProcSpec{
		Path: a.T3Bin, Args: []string{"serve", "--host", "127.0.0.1", "--port", strconv.Itoa(cmp.Or(a.Port, 3773)), "--no-browser"},
		Env: e, UID: a.UID, GID: a.GID, Dir: a.Home, DropLine: dropSecretLine,
	}
}

var secretLine = regexp.MustCompile(`(?i)(token|pair|credential|secret|password)`)

func dropSecretLine(line string) bool { return secretLine.MatchString(line) }

func (a *AgentExec) run(ctx context.Context, stdin []byte, path string, args ...string) ([]byte, error) {
	return a.runFor(ctx, 60*time.Second, stdin, path, args...)
}

func (a *AgentExec) runFor(ctx context.Context, timeout time.Duration, stdin []byte, path string, args ...string) ([]byte, error) {
	return a.runEnv(ctx, timeout, nil, stdin, path, args...)
}

func (a *AgentExec) runEnv(ctx context.Context, timeout time.Duration, extraEnv []string, stdin []byte, path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // 固定命令与参数，不来自外部输入
	cmd.Env = append(a.baseEnv(), extraEnv...)
	cmd.Dir = a.Home
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: a.UID, Gid: a.GID, Groups: []uint32{}}}
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// 严禁透传 CLI stderr（可能含凭据），仅将 SQLite 缺表映射为哨兵错误。
		if path == SQLiteBin && strings.Contains(stderr.String(), "no such table: scheduled_tasks") {
			err = errors.Join(err, errScheduledTasksMissing)
		}
		return nil, commandError(path, args, err)
	}
	return stdout.Bytes(), nil
}

func (a *AgentExec) SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	out, err := a.runFor(ctx, 8*time.Minute, plan, a.Self, "write-capabilities")
	if err != nil {
		return CapabilityReport{}, err
	}
	return decodeCapabilityReport(out)
}

func decodeCapabilityReport(out []byte) (CapabilityReport, error) {
	var rep struct {
		CapabilityReport
		Failures []string `json:"failures"`
	}
	if err := json.Unmarshal(lastJSON(out), &rep); err != nil {
		return CapabilityReport{}, fmt.Errorf("decode capability report: %w", err)
	}
	if len(rep.Failures) > 0 {
		return rep.CapabilityReport, &CapabilityApplyError{Failures: rep.Failures}
	}
	return rep.CapabilityReport, nil
}

func (a *AgentExec) WriteSecrets(ctx context.Context, files []SecretFile) error {
	if files == nil {
		files = []SecretFile{}
	}
	b, err := json.Marshal(files)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, b, a.Self, "write-secrets")
	return err
}

// 密钥写入 tmpfs（0400）并删除旧文件；tmpfs 未挂载时有密钥即报错，不回退到持久卷。
func WriteSecretsFromStdin(dir string) error { return writeSecrets(os.Stdin, dir) }

func writeSecrets(r io.Reader, dir string) error {
	var files []SecretFile
	if err := json.NewDecoder(r).Decode(&files); err != nil {
		return fmt.Errorf("decode secrets: %w", err)
	}
	if err := ValidateSecrets(files); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		if len(files) == 0 {
			return nil
		}
		return fmt.Errorf("the secrets directory %s is not mounted", dir)
	}
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range files {
		keep[f.Name] = true
		dst := filepath.Join(dir, f.Name)
		if err := writeAtomicFile(dst, []byte(f.Content), 0o400); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if !keep[e.Name()] {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (a *AgentExec) WriteFiles(ctx context.Context, files []File) error {
	b, err := json.Marshal(files)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, b, a.Self, "write-files")
	return err
}

func (a *AgentExec) SignalProviderReload(ctx context.Context, revision int64) error {
	f, err := providerReloadFile(a.Home, a.T3Home, revision, time.Now())
	if err != nil {
		return err
	}
	return a.WriteFiles(ctx, []File{f})
}

// 内容带版本与时间，保证每次写入内容不同以触发重载。
func providerReloadFile(home, t3Home string, revision int64, now time.Time) (File, error) {
	rel, err := filepath.Rel(home, t3Home)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return File{}, fmt.Errorf("t3 home %s is not inside the agent home", t3Home)
	}
	b, err := json.Marshal(map[string]any{"revision": revision, "at": now.UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return File{}, err
	}
	return File{Path: filepath.ToSlash(filepath.Join(rel, ProviderReloadFile)), Content: string(b), Mode: 0o600}, nil
}

func (a *AgentExec) IssuePairing(ctx context.Context, scopes []string, label string) (*Pairing, error) {
	args := []string{"auth", "pairing", "create", "--json", "--label", label}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	out, err := a.run(ctx, nil, a.T3Bin, args...)
	if err != nil {
		return nil, err
	}
	var p Pairing
	if err := json.Unmarshal(lastJSON(out), &p); err != nil || p.Credential == "" {
		return nil, errors.New("unexpected output from t3 auth pairing create")
	}
	return &p, nil
}

func (a *AgentExec) IssueSession(ctx context.Context, scopes []string, ttl, label string) (string, error) {
	args := []string{"auth", "session", "issue", "--token-only", "--ttl", ttl, "--label", label}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	out, err := a.run(ctx, nil, a.T3Bin, args...)
	if err != nil {
		return "", err
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	if len(lines) == 0 {
		return "", errors.New("unexpected output from t3 auth session issue")
	}
	// 令牌是最后一个字段（容忍之前的提示行）；令牌不含空白。
	return lines[len(lines)-1], nil
}

func isInternalHelperSession(label string, scopes []string) bool {
	if len(scopes) != 1 {
		return false
	}
	switch label {
	case "opengent-admin":
		return scopes[0] == "access:write"
	case "opengent-drain":
		return scopes[0] == "environment:maintain"
	case "opengent-activity":
		return scopes[0] == "orchestration:read"
	default:
		return false
	}
}

func (a *AgentExec) RevokeSessions(ctx context.Context, label string) (int, error) {
	out, err := a.run(ctx, nil, a.T3Bin, "auth", "session", "list", "--json")
	if err != nil {
		return 0, err
	}
	var sessions []struct {
		SessionID string   `json:"sessionId"`
		Scopes    []string `json:"scopes"`
		Client    struct {
			Label string `json:"label"`
		} `json:"client"`
	}
	if err := json.Unmarshal(lastJSON(out), &sessions); err != nil {
		return 0, errors.New("unexpected output from t3 auth session list")
	}
	n := 0
	for _, s := range sessions {
		if s.SessionID == "" {
			continue
		}
		if label != "" {
			if s.Client.Label != label {
				continue
			}
		} else if isInternalHelperSession(s.Client.Label, s.Scopes) {
			continue
		}
		if _, err := a.run(ctx, nil, a.T3Bin, "auth", "session", "revoke", s.SessionID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// 跳过 CLI 在 JSON 前打印的提示行。
func lastJSON(out []byte) []byte {
	if i := bytes.IndexAny(out, "{["); i >= 0 {
		return out[i:]
	}
	return out
}

func WriteFilesFromStdin(home, t3Home string) error {
	var files []File
	if err := json.NewDecoder(os.Stdin).Decode(&files); err != nil {
		return fmt.Errorf("decode files: %w", err)
	}
	if err := ValidateFiles(files); err != nil {
		return err
	}
	if err := os.MkdirAll(t3Home, 0o700); err != nil {
		return err
	}
	seedT3CompileCache(home, DefaultT3CompileCacheSeedDir)
	for _, f := range files {
		dst := filepath.Join(home, filepath.Clean(f.Path))
		if !strings.HasPrefix(dst, filepath.Clean(home)+string(filepath.Separator)) {
			return fmt.Errorf("file path %q escapes the home directory", f.Path)
		}
		if f.Delete {
			if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		content := []byte(f.Content)
		if f.MergeJSON {
			merged, err := mergeJSONFile(dst, content)
			if err != nil {
				return fmt.Errorf("merge %q: %w", f.Path, err)
			}
			content = merged
			if filepath.ToSlash(filepath.Clean(f.Path)) == T3SettingsFile {
				content, err = applyPlatformSettingsDefaults(content)
				if err != nil {
					return fmt.Errorf("apply platform defaults in %q: %w", f.Path, err)
				}
			}
			if len(f.ModelLists) > 0 {
				content, err = normalizeModelSelections(content, f.ModelLists)
				if err != nil {
					return fmt.Errorf("normalize model selections in %q: %w", f.Path, err)
				}
			}
		}
		mode := os.FileMode(f.Mode)
		if mode == 0 {
			mode = 0o600
		}
		if err := writeAtomicFile(dst, content, mode); err != nil {
			return err
		}
	}
	return nil
}

// 独占创建临时文件，防复用旧权限或跟随预置符号链接。
func writeAtomicFile(dst string, content []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dst), snapshot.WriterTempPrefix+"*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(mode); err != nil {
		return errors.Join(fmt.Errorf("set file permissions: %w", err), f.Close())
	}
	_, writeErr := f.Write(content)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("write temporary file: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("replace file: %w", err)
	}
	return nil
}

const (
	DefaultT3CompileCacheSeedDir = "/opt/t3/compile-cache-seed"
	compileCacheSeedMarker       = ".seeded"
	compileCacheSeedDigestFile   = ".seed-digest"
)

type compileCacheSeedEngine struct {
	name  string
	files []string
}

func seedEngineDirs(seedDir string) ([]string, bool) {
	engines, err := os.ReadDir(seedDir)
	if err != nil {
		return nil, false
	}
	var names []string
	for _, eng := range engines {
		if !eng.IsDir() || strings.HasPrefix(eng.Name(), ".") {
			continue
		}
		names = append(names, eng.Name())
	}
	return names, len(names) > 0
}

func allSeedEngineDirsPresent(dstRoot string, engineNames []string) bool {
	for _, name := range engineNames {
		info, err := os.Stat(filepath.Join(dstRoot, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return len(engineNames) > 0
}

// 仅做 stat 摘要（不读文件内容），用于旧镜像缺少 .seed-digest 时判断持久卷是否已按当前镜像种子目录补齐。
func t3CompileCacheSeedFingerprint(seedDir string) (string, []compileCacheSeedEngine, bool) {
	engines, err := os.ReadDir(seedDir)
	if err != nil {
		return "", nil, false
	}
	h := sha256.New()
	var list []compileCacheSeedEngine
	for _, eng := range engines {
		if !eng.IsDir() || strings.HasPrefix(eng.Name(), ".") {
			continue
		}
		srcEngine := filepath.Join(seedDir, eng.Name())
		entries, err := os.ReadDir(srcEngine)
		if err != nil {
			continue
		}
		var files []string
		for _, f := range entries {
			if strings.HasPrefix(f.Name(), ".") || f.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			files = append(files, f.Name())
			_, _ = fmt.Fprintf(h, "%s/%s:%d\n", eng.Name(), f.Name(), info.Size())
		}
		if len(files) > 0 {
			list = append(list, compileCacheSeedEngine{name: eng.Name(), files: files})
		}
	}
	if len(list) == 0 {
		return "", nil, false
	}
	return hex.EncodeToString(h.Sum(nil)), list, true
}

// 将镜像构建期预热的 V8 编译缓存补齐到持久卷家目录（K8s PVC / systemd 绑定挂载 / 既有卷均会遮蔽镜像内的 /home/agent/.cache）。
func seedT3CompileCache(home, seedDir string) {
	dstRoot := filepath.Join(home, ".cache", "t3code", "compile-cache")
	markerPath := filepath.Join(dstRoot, compileCacheSeedMarker)
	// 构建期生成的 .seed-digest 使稳态快速路径仅需读两个小文件并核对顶层引擎目录，避免遍历数百个缓存文件。
	var precomputedDigest string
	if rawDigest, err := os.ReadFile(filepath.Join(seedDir, compileCacheSeedDigestFile)); err == nil { //nolint:gosec // 只读镜像固定种子目录
		if d := strings.TrimSpace(string(rawDigest)); d != "" {
			precomputedDigest = d
			if rawMarker, merr := os.ReadFile(markerPath); merr == nil && strings.TrimSpace(string(rawMarker)) == d { //nolint:gosec // 固定家目录缓存标记路径
				if engineNames, ok := seedEngineDirs(seedDir); ok && allSeedEngineDirsPresent(dstRoot, engineNames) {
					return
				}
			}
		}
	}
	fp, engines, ok := t3CompileCacheSeedFingerprint(seedDir)
	if !ok {
		return
	}
	if precomputedDigest != "" {
		fp = precomputedDigest
	}
	if raw, err := os.ReadFile(markerPath); err == nil && strings.TrimSpace(string(raw)) == fp { //nolint:gosec // 固定家目录缓存标记路径
		engineNames := make([]string, len(engines))
		for i, eng := range engines {
			engineNames[i] = eng.name
		}
		if allSeedEngineDirsPresent(dstRoot, engineNames) {
			return
		}
	}
	complete := true
	for _, eng := range engines {
		srcEngine := filepath.Join(seedDir, eng.name)
		dstEngine := filepath.Join(dstRoot, eng.name)
		createdDir := false
		for _, name := range eng.files {
			dstFile := filepath.Join(dstEngine, name)
			if _, err := os.Lstat(dstFile); err == nil {
				continue
			}
			if !createdDir {
				if err := os.MkdirAll(dstEngine, 0o700); err != nil {
					complete = false
					break
				}
				createdDir = true
			}
			data, err := os.ReadFile(filepath.Join(srcEngine, name)) //nolint:gosec // 只读镜像固定种子目录
			if err != nil {
				complete = false
				continue
			}
			if err := writeAtomicFile(dstFile, data, 0o600); err != nil {
				complete = false
			}
		}
	}
	if complete {
		if err := os.MkdirAll(dstRoot, 0o700); err == nil {
			_ = writeAtomicFile(markerPath, []byte(fp), 0o600)
		}
	}
}

// 仅保留固定命令名与退出码，剥离可能含凭据的参数与输出。
func commandError(path string, args []string, err error) error {
	command := filepath.Base(path)
	if len(args) > 0 {
		command += " " + args[0]
	}
	return fmt.Errorf("%s: %w", command, err)
}

func mergeJSONFile(path string, patch []byte) ([]byte, error) {
	merged := map[string]json.RawMessage{}
	if existing, err := os.ReadFile(path); err == nil { //nolint:gosec // 路径已校验在 agent 家目录内
		if err := json.Unmarshal(existing, &merged); err != nil {
			return nil, fmt.Errorf("existing file is not a JSON object: %w", err)
		}
		if merged == nil {
			return nil, errors.New("existing file is not a JSON object")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var updates map[string]json.RawMessage
	if err := json.Unmarshal(patch, &updates); err != nil {
		return nil, fmt.Errorf("patch is not a JSON object: %w", err)
	}
	if updates == nil {
		return nil, errors.New("patch is not a JSON object")
	}
	for key, value := range updates {
		merged[key] = value
	}
	return json.MarshalIndent(merged, "", "  ")
}

func (a *AgentExec) PackVolumes(ctx context.Context, w io.Writer, format int) error {
	return a.stream(ctx, "snapshot-pack", format, nil, w)
}

func (a *AgentExec) UnpackVolumes(ctx context.Context, r io.Reader, format int) error {
	return a.stream(ctx, "snapshot-unpack", format, r, nil)
}

func (a *AgentExec) stream(ctx context.Context, sub string, format int, stdin io.Reader, stdout io.Writer) error {
	args := []string{sub}
	if format == snapshotFormatRaw {
		args = append(args, "--raw")
	}
	if stdin != nil {
		args = append(args, "--framed")
	}
	cmd := exec.CommandContext(ctx, a.Self, args...) //nolint:gosec // 固定子命令与参数
	cmd.Env = a.baseEnv()
	cmd.Dir = a.Home
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: a.UID, Gid: a.GID, Groups: []uint32{}}}
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	var err error
	if stdin != nil {
		err = runFramedInput(cmd, stdin)
	} else {
		err = cmd.Run()
	}
	if err != nil {
		return fmt.Errorf("og-init %s: %w", sub, err)
	}
	return nil
}

// 跨子进程保留上游读错误：os/exec 默认 stdin 管道在出错时直接关闭，
// 会让 snapshot-unpack 误以为正常 EOF 而提交未认证的恢复数据。
func runFramedInput(cmd *exec.Cmd, r io.Reader) error {
	w, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = w.Close()
		return err
	}
	fw := FrameWriter{W: w}
	_, streamErr := io.Copy(fw, r)
	if streamErr == nil {
		streamErr = fw.Close()
	}
	closeErr := w.Close()
	return errors.Join(streamErr, closeErr, cmd.Wait())
}
