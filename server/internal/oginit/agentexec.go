package oginit

import (
	"bytes"
	"cmp"
	"context"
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

// AgentExec 以 agent 身份执行命令（T3 CLI 与写入家目录文件）。root 没有 CAP_DAC_OVERRIDE，进不了 agent 的 0700
// 家目录，所以家目录下的一切操作都以 agent 身份执行（M0 发现 2）。
type AgentExec struct {
	UID, GID uint32
	Home     string
	T3Home   string
	T3Bin    string
	// Self 是 og-init 自身路径，用于以 agent 身份执行 write-files 子命令。
	Self string
	// Port 是 T3 在回环上的端口，为 0 时使用 3773。
	Port int
}

// CapabilityApplyError 表示计划已被正确解析，但一个或多个 Agent 适配器未能达到期望状态。
// 冷启动可以继续启动 T3，后续的能力同步仍应返回失败以触发重试。
type CapabilityApplyError struct {
	Failures []string
}

// Error 返回适配器报告的失败原因，不包含同步计划正文。
func (e *CapabilityApplyError) Error() string {
	return "capability apply failed: " + strings.Join(e.Failures, "; ")
}

func (a *AgentExec) baseEnv() []string {
	return []string{
		"HOME=" + a.Home, "USER=agent", "LOGNAME=agent", "T3CODE_HOME=" + a.T3Home, "LANG=C.UTF-8",
		// /opt/opengent/bin 在前：平台的 Agent 包装脚本（拒绝订阅登录，R8）优先于原始命令行。
		"PATH=/opt/opengent/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
}

// RuntimeSpec 返回以 agent 身份运行 T3 Runtime 的进程规格。T3 只监听回环（D-011）；
// 密钥只经环境变量传入，不出现在进程参数里（M0 发现 3）。
func (a *AgentExec) RuntimeSpec(env map[string]string) ProcSpec {
	e := a.baseEnv()
	for k, v := range env {
		e = append(e, k+"="+v)
	}
	// curl 等客户端出于 httpoxy 防护在明文 HTTP 下只读取小写的 http_proxy（忽略大写的 HTTP_PROXY）；
	// 镜像代理变量到小写，与 code-server（ide.go）保持一致，避免明文 HTTP 绕过出站代理。
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := env[k]; v != "" {
			e = append(e, strings.ToLower(k)+"="+v)
		}
	}
	// 平台模式（M3 R0 / R12）：T3 不在启动时签发或打印配对凭据，凭据只由平台经 og-init 按成员签发。放在平台下发的
	// 环境变量之后，不能被覆盖（exec 取同名变量的最后一个）。dropSecretLine 保留为兜底。
	// 实例容器不允许创建用户命名空间，Chrome 的沙箱起不来；容器本身是隔离边界，T3 的浏览器标签页不再套一层沙箱。
	e = append(e, "T3CODE_SERVER_BROWSER_SANDBOX=0")
	e = append(e, "T3CODE_OPENGENT_PLATFORM=1")
	return ProcSpec{
		Path: a.T3Bin, Args: []string{"serve", "--host", "127.0.0.1", "--port", strconv.Itoa(cmp.Or(a.Port, 3773)), "--no-browser"},
		Env: e, UID: a.UID, GID: a.GID, Dir: a.Home, DropLine: dropSecretLine,
	}
}

// secretLine 匹配 T3 启动时打印的配对凭据与配对地址（M0 发现 4，私有镜像去掉之前在 og-init 过滤）。
var secretLine = regexp.MustCompile(`(?i)(token|pair|credential|secret|password)`)

func dropSecretLine(line string) bool { return secretLine.MatchString(line) }

func (a *AgentExec) run(ctx context.Context, stdin []byte, path string, args ...string) ([]byte, error) {
	return a.runFor(ctx, 60*time.Second, stdin, path, args...)
}

func (a *AgentExec) runFor(ctx context.Context, timeout time.Duration, stdin []byte, path string, args ...string) ([]byte, error) {
	return a.runEnv(ctx, timeout, nil, stdin, path, args...)
}

// runEnv 与 runFor 相同，另在基础环境之后追加 extraEnv（例如安装 ACP Agent 时的代理设置）。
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
		// CLI 可能把凭据或配置正文写到 stderr，不能把原始输出传到日志或响应中。
		// SQLite 的已知缺表状态只转换为固定哨兵，保留首次启动时没有定时任务的语义。
		if path == SQLiteBin && strings.Contains(stderr.String(), "no such table: scheduled_tasks") {
			err = errors.Join(err, errScheduledTasksMissing)
		}
		return nil, commandError(path, args, err)
	}
	return stdout.Bytes(), nil
}

// SyncCapabilities 以 agent 身份执行 Skill、MCP 与插件的同步计划（write-capabilities 子命令，计划经标准输入传递），
// 返回子命令输出的警告与移除条目名称。安装插件会调用 Agent 的命令行，最长 8 分钟（与实例配置调用预算一致）。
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

// WriteSecrets 以 agent 身份整体替换 SecretsDir 中的密钥文件（write-secrets 子命令，内容经标准输入传递）。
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

// WriteSecretsFromStdin 是 write-secrets 子命令（以 agent 身份运行）：从标准输入读取密钥文件，写入 dir（权限 0400），
// 删除不在列表中的旧文件。dir 不存在（执行目标没有挂载密钥 tmpfs）时：没有密钥则什么也不做，有密钥则报错，
// 不会退而写到持久卷。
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

// WriteFiles 以 agent 身份把文件写入家目录（同时确保 T3 home 存在）。
func (a *AgentExec) WriteFiles(ctx context.Context, files []File) error {
	b, err := json.Marshal(files)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, b, a.Self, "write-files")
	return err
}

// SignalProviderReload 以 agent 身份写入 T3 home 下的 ProviderReloadFile（经 write-files 子命令，先写临时文件再改名）。
func (a *AgentExec) SignalProviderReload(ctx context.Context, revision int64) error {
	f, err := providerReloadFile(a.Home, a.T3Home, revision, time.Now())
	if err != nil {
		return err
	}
	return a.WriteFiles(ctx, []File{f})
}

// providerReloadFile 构造重载信号文件：路径相对 agent 家目录，内容带版本与时间，保证每次都不同。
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

// IssuePairing 签发一次性配对凭据。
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

// IssueSession 签发指定权限范围的 T3 Bearer 会话（`t3 auth session issue --token-only`），返回令牌。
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

// RevokeSessions 吊销 T3 会话：label 为空时全部（成员被移出项目、实例转移等，需求文档 §7.3），否则只吊销经该标签的
// 配对凭据建立的会话（受控访问到期或吊销）。
func (a *AgentExec) RevokeSessions(ctx context.Context, label string) (int, error) {
	out, err := a.run(ctx, nil, a.T3Bin, "auth", "session", "list", "--json")
	if err != nil {
		return 0, err
	}
	var sessions []struct {
		SessionID string `json:"sessionId"`
		Client    struct {
			Label string `json:"label"`
		} `json:"client"`
	}
	if err := json.Unmarshal(lastJSON(out), &sessions); err != nil {
		return 0, errors.New("unexpected output from t3 auth session list")
	}
	n := 0
	for _, s := range sessions {
		if s.SessionID == "" || (label != "" && s.Client.Label != label) {
			continue
		}
		if _, err := a.run(ctx, nil, a.T3Bin, "auth", "session", "revoke", s.SessionID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// lastJSON 返回输出中从第一个 { 或 [ 开始的部分（容忍 CLI 在 JSON 前打印的提示行）。
func lastJSON(out []byte) []byte {
	if i := bytes.IndexAny(out, "{["); i >= 0 {
		return out[i:]
	}
	return out
}

// WriteFilesFromStdin 是 write-files 子命令（以 agent 身份运行）：从标准输入读取文件列表并写入家目录。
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

// writeAtomicFile 使用独占创建的临时文件，避免复用旧文件的权限或跟随预置的符号链接。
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

// commandError 只保留固定的命令名和退出错误；参数其余部分及输出可能含凭据。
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

// PackVolumes 以 agent 身份执行 snapshot-pack 子命令，把 tar + zstd 流写入 w（快照，M2 S3）。只有 agent 能读 0700 的
// 家目录，因此不能由 og-init 直接打包。
//
// format 为 2 时输出未压缩的 tar 流（快照格式 v2）。
func (a *AgentExec) PackVolumes(ctx context.Context, w io.Writer, format int) error {
	return a.stream(ctx, "snapshot-pack", format, nil, w)
}

// UnpackVolumes 以 agent 身份执行 snapshot-unpack 子命令，从 r 恢复持久卷。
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

// runFramedInput preserves upstream read failures across the subprocess boundary.
// os/exec's ordinary stdin copier closes the pipe on error, which otherwise looks
// like a successful EOF to snapshot-unpack and could publish an unverified restore.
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
