package imagebuild

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// K8s 构建 Pod 中各容器之间的约定（provider/k8s 渲染 Pod 时使用同一组路径）。每个卷只挂载进需要它的容器，后面运行的不可信
// 容器对受信步骤写下的内容只有只读权限：
//
//   - prepare（init，受信）：读取规范、拉取令牌与请求，在 WorkDir 写出构建上下文；按 digest 拉取基础镜像为 BaseDir 中的
//     OCI layout（build 只读挂载）；下载漏洞库到 TrivyDir（只有扫描与 publish 只读挂载）。重新扫描时改为拉取已推送的产物，
//     直接写出 CheckedDir；
//   - build（init，不可信）：rootless BuildKit，把产物写到 WorkDir/out/image.tar，看不到任何令牌；
//   - check（init，受信）：在只属于自己的 ScratchDir 中按白名单解包产物，执行 plan 2.3 的结构检查与规范化、新增层上限，把
//     最终镜像（OCI layout 与 docker-archive）、冒烟上下文与检查结果写到 CheckedDir；
//   - smoke（init，不可信）：rootless BuildKit 以 agent 用户、无网络（RUN --network=none）在最终镜像上运行冒烟检查，只读挂载
//     CheckedDir；
//   - scan（init，Trivy 镜像）：离线扫描 CheckedDir 中的 docker-archive，报告与退出状态写到 ScanDir；
//   - publish（主容器，受信）：读取检查结果与扫描报告，检查存储配额后以推送令牌推送最终镜像，把回报给控制面的状态写成带
//     随机数的结果行（ResultPrefix）。
//
// 受信步骤的失败写入容器的终止消息（StepOutcome 的 JSON），调和器据此回报错误码。
const (
	// InputDir 是构建 Secret 的只读挂载目录。
	InputDir = "/run/opengent-build"
	// WorkDir 是构建上下文与不可信产物的共享目录。
	WorkDir = "/work"
	// BaseDir 是基础镜像 OCI layout 的只读挂载目录。
	BaseDir = "/base"
	// CheckedDir 是受信检查结果的输出目录。
	CheckedDir = "/checked"
	// TrivyDir 是漏洞数据库的共享目录。
	TrivyDir = "/trivy"
	// ScanDir 是扫描报告与退出状态的输出目录。
	ScanDir = "/scan"
	// ScratchDir 是仅受信检查步骤可写的临时目录。
	ScratchDir = "/scratch"

	// InputDir 中的文件（构建 Secret 的键）。
	// InputSpec 是构建 Secret 中的镜像规范文件名。
	InputSpec = "spec.json"
	// InputPullToken 是构建 Secret 中的基础镜像拉取令牌文件名。
	InputPullToken = "pull-token"
	// InputPushToken 是构建 Secret 中的单仓库推送令牌文件名。
	InputPushToken = "push-token"
	// InputNonce 是构建 Secret 中用于鉴别结果行的随机数文件名。
	InputNonce = "nonce"
	// InputDBToken 是构建 Secret 中的漏洞库拉取令牌文件名。
	InputDBToken = "db-token"
	// InputRescanToken 是构建 Secret 中的重新扫描拉取令牌文件名。
	InputRescanToken = "rescan-token"
	// InputRequest 是构建 Secret 中的非凭据参数文件名。
	InputRequest = "request.json"

	// WorkDir 中的路径。
	// WorkContext 是 WorkDir 中的构建上下文子目录名。
	WorkContext = "context"
	// WorkOut 是 WorkDir 中的不可信产物子目录名。
	WorkOut = "out"
	// OutputFile 是构建步骤写入 WorkOut 的 OCI tar 文件名。
	OutputFile = "image.tar"

	// BaseDir 与 CheckedDir 中的路径：Layout 是 OCI layout，Digest 是其中镜像的 manifest digest。
	// Layout 是基础或检查结果目录中的 OCI layout 子目录名。
	Layout = "layout"
	// Digest 是记录 OCI 镜像 manifest digest 的文件名。
	Digest = "digest"
	// CheckedTar 是供 Trivy 读取的 docker-archive 文件名。
	CheckedTar = "image.tar"
	// CheckedMeta 是受信检查写给发布步骤的结果文件名。
	CheckedMeta = "check.json"
	// SmokeDir 是冒烟检查的构建上下文子目录名。
	SmokeDir = "smoke"

	// ScanDir 中的文件：Trivy 的 JSON 报告与退出状态（nodb 表示没有可用的漏洞库）。
	// ScanReport 是 Trivy 的 JSON 扫描报告文件名。
	ScanReport = "report.json"
	// ScanExit 是扫描退出状态文件名，nodb 表示漏洞库不可用。
	ScanExit = "exit"

	// EnvProxy 是受信步骤使用的出站代理 CONNECT 地址（host:port），由 Operator 注入、经 config.LoadBuildStepEnv 读取。
	EnvProxy = "OPENGENT_BUILD_PROXY"

	// ResultPrefix 开头的行是 publish 的结果：ResultPrefix + 随机数 + 空格 + "<序号>/<总数>" + 空格 + 一段数据（回报状态的
	// protojson 经 gzip 与 base64 后切分）。随机数只在构建 Secret 中，不可信容器不能伪造（也写不到 publish 的标准输出）。
	ResultPrefix = "opengent-build-result "

	// resultChunk 是一行结果数据的长度（远小于日志读取的 64 KiB 行上限）。
	resultChunk = 32 << 10
	// maxResultBytes 是解码后的结果大小上限。
	maxResultBytes = 16 << 20
	// maxScanReport 是读取的扫描报告大小上限。
	maxScanReport = 256 << 20
	// SmokeUser 是冒烟检查使用的用户（Runtime 镜像中的 agent）。
	SmokeUser = "10001:10001"
)

// BuildRequest 是构建 Secret 中除令牌外的参数（来自 RunImageBuild）。
type BuildRequest struct {
	MaxAddedBytes         int64    `json:"max_added_bytes,omitempty"`
	StorageLimited        bool     `json:"storage_limited,omitempty"`
	StorageRemainingBytes int64    `json:"storage_remaining_bytes,omitempty"`
	StoredLayers          []string `json:"stored_layers,omitempty"`
	// DBRepositories / JavaDBRepositories 是漏洞库来源（按顺序尝试）；DBServer 是 db-token 适用的仓库主机。
	DBRepositories     []string `json:"db_repositories,omitempty"`
	JavaDBRepositories []string `json:"java_db_repositories,omitempty"`
	DBServer           string   `json:"db_server,omitempty"`
	// RescanImage 不为空时重新扫描已推送的产物（按 digest），不构建、不推送。
	RescanImage string `json:"rescan_image,omitempty"`
}

// CheckMeta 是 check（或重新扫描时的 prepare）写给 publish 的结果。
type CheckMeta struct {
	Layers      []Layer  `json:"layers"`
	AddedBytes  int64    `json:"added_bytes"`
	Stripped    []string `json:"stripped"`
	BaseDiffIDs []string `json:"base_diff_ids"`
}

// StepOutcome 是受信步骤写入终止消息的结果。
type StepOutcome struct {
	Phase   string `json:"phase"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// ParseStepOutcome 解析受信容器的终止消息；不是 StepOutcome 时返回 false。
func ParseStepOutcome(msg string) (StepOutcome, bool) {
	var o StepOutcome
	if err := json.Unmarshal([]byte(strings.TrimSpace(msg)), &o); err != nil || o.Phase == "" {
		return StepOutcome{}, false
	}
	return o, true
}

// ResultLines 返回 publish 写到标准输出的结果行（不含换行）。
func ResultLines(nonce string, st *tunnelv1.ImageBuildStatus) ([]string, error) {
	raw, err := protojson.Marshal(st)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	n := max((len(data)+resultChunk-1)/resultChunk, 1)
	out := make([]string, 0, n)
	for i := range n {
		part := data[i*resultChunk : min((i+1)*resultChunk, len(data))]
		out = append(out, fmt.Sprintf("%s%s %d/%d %s", ResultPrefix, nonce, i+1, n, part))
	}
	return out, nil
}

// ResultCollector 从 publish 的输出中收集结果行（只认带本次随机数的行）。
type ResultCollector struct {
	nonce string
	parts []string
	got   int
}

// NewResultCollector 创建 ResultCollector。
func NewResultCollector(nonce string) *ResultCollector { return &ResultCollector{nonce: nonce} }

// Add 处理一行；是本次构建的结果行时返回 true（调用方不再把它写入日志）。
func (c *ResultCollector) Add(line string) bool {
	if c.nonce == "" {
		return false
	}
	rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), ResultPrefix+c.nonce+" ")
	if !ok {
		return false
	}
	pos, data, ok := strings.Cut(rest, " ")
	if !ok {
		return true
	}
	is, ns, ok := strings.Cut(pos, "/")
	i, err1 := strconv.Atoi(is)
	n, err2 := strconv.Atoi(ns)
	if !ok || err1 != nil || err2 != nil || n < 1 || n > 1024 || i < 1 || i > n {
		return true
	}
	if len(c.parts) != n {
		c.parts, c.got = make([]string, n), 0
	}
	if c.parts[i-1] == "" {
		c.got++
	}
	c.parts[i-1] = data
	return true
}

// Result 返回收集到的状态；结果不完整或无法解码时返回 false。
func (c *ResultCollector) Result() (*tunnelv1.ImageBuildStatus, bool) {
	if len(c.parts) == 0 || c.got != len(c.parts) {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(c.parts, ""))
	if err != nil {
		return nil, false
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	js, err := io.ReadAll(io.LimitReader(gz, maxResultBytes))
	if err != nil {
		return nil, false
	}
	st := &tunnelv1.ImageBuildStatus{}
	if err := protojson.Unmarshal(js, st); err != nil {
		return nil, false
	}
	return st, true
}

// stepArgs 是各步骤的参数。
type stepArgs struct {
	step                          string
	baseImage, platform, dfSHA    string
	repository, tag               string
	maxOutput                     int64
	input, work, base, checked    string
	trivy, scan, scratch          string
	baseCache, trivyCache         string
	wait                          time.Duration
	request                       BuildRequest
	spec                          []byte
	nonce                         string
	pull, push, dbReg, rescanAuth Registry
}

// RunStep 执行 opengent-operator build-step prepare|check|publish（在构建 Pod 的受信容器中），返回进程退出码。
func RunStep(ctx context.Context, args []string, stdout io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stdout, "usage: build-step prepare|check|publish [flags]")
		return 2
	}
	fs := flag.NewFlagSet("build-step "+args[0], flag.ContinueOnError)
	fs.SetOutput(stdout)
	a := stepArgs{step: args[0]}
	fs.StringVar(&a.baseImage, "base-image", "", "base image pinned by digest (prepare)")
	fs.StringVar(&a.platform, "platform", domain.PlatformAMD64, "target platform")
	fs.StringVar(&a.dfSHA, "dockerfile-sha256", "", "SHA-256 of the revision's Dockerfile (prepare)")
	fs.StringVar(&a.repository, "repository", "", "push repository (publish)")
	fs.StringVar(&a.tag, "tag", "", "push tag (publish)")
	fs.Int64Var(&a.maxOutput, "max-output-bytes", 0, "limit of the unpacked build output (check)")
	fs.StringVar(&a.input, "input", InputDir, "directory with the build inputs")
	fs.StringVar(&a.work, "work", WorkDir, "build work directory")
	fs.StringVar(&a.base, "base", BaseDir, "base image directory")
	fs.StringVar(&a.checked, "checked", CheckedDir, "checked image directory")
	fs.StringVar(&a.trivy, "trivy", TrivyDir, "vulnerability database directory")
	fs.StringVar(&a.scan, "scan", ScanDir, "scan report directory")
	fs.StringVar(&a.scratch, "scratch", ScratchDir, "check-only scratch directory")
	fs.StringVar(&a.baseCache, "base-cache", "", "persistent base-image cache directory (prepare)")
	fs.StringVar(&a.trivyCache, "trivy-cache", "", "persistent vulnerability database cache directory (prepare)")
	termination := fs.String("termination-log", "/dev/termination-log", "termination message file")
	fs.DurationVar(&a.wait, "registry-wait", 3*time.Minute, "how long to retry registry requests while the egress policy loads")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	read := func(file string) string {
		b, _ := os.ReadFile(filepath.Join(a.input, file)) //nolint:gosec // 构建 Secret 的挂载目录
		return strings.TrimSpace(string(b))
	}
	proxy := config.LoadBuildStepEnv().Proxy
	a.pull, a.push = Registry{Token: read(InputPullToken), Proxy: proxy}, Registry{Token: read(InputPushToken), Proxy: proxy}
	a.dbReg, a.rescanAuth = Registry{Token: read(InputDBToken), Proxy: proxy}, Registry{Token: read(InputRescanToken), Proxy: proxy}
	a.nonce = read(InputNonce)
	a.spec, _ = os.ReadFile(filepath.Join(a.input, InputSpec)) //nolint:gosec // 构建 Secret 的挂载目录
	if raw := read(InputRequest); raw != "" {
		if err := json.Unmarshal([]byte(raw), &a.request); err != nil {
			_, _ = fmt.Fprintf(stdout, "[%s] invalid build request\n", a.step)
			writeOutcome(*termination, StepOutcome{Phase: domain.BuildFailed, Code: domain.BuildErrPrepareFailed, Message: "invalid build request"})
			return 1
		}
	}
	var err error
	defaultCode := domain.BuildErrPrepareFailed
	switch a.step {
	case "prepare":
		err = prepare(ctx, a, stdout)
	case "check":
		defaultCode = domain.BuildErrPublishFailed
		err = check(ctx, a, stdout)
	case "publish":
		defaultCode = domain.BuildErrPublishFailed
		err = publish(ctx, a, stdout)
	default:
		_, _ = fmt.Fprintf(stdout, "unknown build step %q\n", a.step)
		return 2
	}
	if err == nil {
		writeOutcome(*termination, StepOutcome{Phase: "ok"})
		return 0
	}
	o := StepOutcome{Phase: domain.BuildFailed, Code: defaultCode, Message: "internal error in the " + a.step + " step"}
	var f *Failure
	if errors.As(err, &f) {
		o = StepOutcome{Phase: f.Phase, Code: f.Code, Message: f.Message}
	} else {
		_, _ = fmt.Fprintf(stdout, "[%s] error: %v\n", a.step, Redact(err.Error(), a.pull.Token, a.push.Token, a.dbReg.Token, a.rescanAuth.Token))
	}
	writeOutcome(*termination, o)
	return 1
}

func writeOutcome(path string, o StepOutcome) {
	raw, _ := json.Marshal(o)
	_ = os.WriteFile(path, raw, 0o600)
}

// retry 反复执行 fn 直到成功、ctx 结束或超过 wait：构建 Pod 启动时出站代理可能还没有加载本次构建的规则。
func retry(ctx context.Context, wait time.Duration, log io.Writer, step string, fn func(ctx context.Context) error) error {
	deadline := time.Now().Add(wait)
	delay := 2 * time.Second
	for {
		actx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		err := fn(actx)
		cancel()
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			return err
		}
		_, _ = fmt.Fprintf(log, "[%s] registry not reachable yet, retrying: %v\n", step, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 15*time.Second)
	}
}

// writeLayout 把镜像写成 dir 中的 OCI layout，并预建 ingest 目录（只读挂载给 BuildKit 时它不需要再创建），返回 manifest digest。
func writeLayout(dir string, img v1.Image) (string, error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		return "", err
	}
	if err := lp.AppendImage(img); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "ingest"), 0o755); err != nil { //nolint:gosec // BuildKit（同一用户）读取
		return "", err
	}
	d, err := img.Digest()
	if err != nil {
		return "", err
	}
	return d.String(), nil
}

func writePublic(path string, b []byte) error {
	return os.WriteFile(path, b, 0o644) //nolint:gosec // 同一 Pod 中后续容器（同一用户）读取，不含令牌
}

func prepare(ctx context.Context, a stepArgs, log io.Writer) error {
	rescan := a.request.RescanImage != ""
	if !rescan {
		_, _ = fmt.Fprintf(log, "[prepare] rendering the build context\n")
		if len(a.spec) == 0 {
			return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the build spec is missing")
		}
		if err := RenderContext(a.spec, a.dfSHA, filepath.Join(a.work, WorkContext)); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(a.work, WorkOut), 0o755); err != nil { //nolint:gosec // 构建容器（同一用户）写入产物
			return err
		}
	}
	_, _ = fmt.Fprintf(log, "[prepare] pulling base image %s (%s)\n", a.baseImage, a.platform)
	var (
		base    Base
		baseImg v1.Image
	)
	var err error
	if a.baseCache != "" {
		base, err = cachedBase(a.baseCache, a.baseImage, a.platform)
		if err == nil {
			if err = activateBaseCache(a.base, a.baseCache, a.baseImage, a.platform, base); err == nil {
				_, _ = fmt.Fprintf(log, "[prepare] reused cached base image %s\n", base.Digest)
			}
		}
	}
	if err != nil || a.baseCache == "" {
		err = retry(ctx, a.wait, log, "prepare", func(ctx context.Context) error {
			var err error
			baseImg, base, err = baseImage(ctx, a.baseImage, a.platform, a.pull)
			if err != nil {
				return err
			}
			if a.baseCache == "" {
				_, err = writeLayout(filepath.Join(a.base, Layout), baseImg)
				return err
			}
			return storeBaseCache(a.baseCache, a.baseImage, a.platform, baseImg, base)
		})
		if err == nil && a.baseCache != "" {
			err = activateBaseCache(a.base, a.baseCache, a.baseImage, a.platform, base)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "pull base image: %v", Redact(err.Error(), a.pull.Token))
	}
	if err := writePublic(filepath.Join(a.base, Digest), []byte(base.Digest)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(log, "[prepare] base image %s (%d layers)\n", base.Digest, len(base.Layers))
	if rescan {
		if err := prepareRescan(ctx, a, base, log); err != nil {
			return err
		}
	}
	prepareScanDBs(ctx, a, log)
	return nil
}

// prepareRescan 按 digest 拉取已推送的产物，写出最终镜像与检查结果（没有新的层，不做结构检查与冒烟）。
func prepareRescan(ctx context.Context, a stepArgs, base Base, log io.Writer) error {
	_, _ = fmt.Fprintf(log, "[prepare] rescanning %s\n", a.request.RescanImage)
	ref, err := name.NewDigest(a.request.RescanImage)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the image must be pinned by digest")
	}
	var img v1.Image
	outer := ctx
	err = retry(ctx, a.wait, log, "prepare", func(context.Context) error {
		var err error
		// 层在之后按需读取，使用整个步骤的 ctx（不是单次尝试的）。
		img, err = remote.Image(ref, a.rescanAuth.options(outer)...)
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "pull the image: %v", Redact(err.Error(), a.rescanAuth.Token))
	}
	if d, err := img.Digest(); err != nil || d.String() != ref.DigestStr() {
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the pulled image does not match its digest")
	}
	layers, added, first, err := ImageLayers(img, base.Layers)
	if err != nil {
		return err
	}
	return writeChecked(a, img, CheckMeta{Layers: layers, AddedBytes: added, Stripped: []string{}}, first, false)
}

// writeChecked 写出最终镜像（OCI layout 与 docker-archive）、检查结果与（构建时）冒烟上下文。
func writeChecked(a stepArgs, img v1.Image, meta CheckMeta, first int, smoke bool) error {
	digest, err := writeLayout(filepath.Join(a.checked, Layout), img)
	if err != nil {
		return err
	}
	if err := writePublic(filepath.Join(a.checked, Digest), []byte(digest)); err != nil {
		return err
	}
	tag, err := name.NewTag("opengent-build-smoke/image:latest")
	if err != nil {
		return err
	}
	if err := tarball.WriteToFile(filepath.Join(a.checked, CheckedTar), tag, img); err != nil {
		return err
	}
	_ = os.Chmod(filepath.Join(a.checked, CheckedTar), 0o644) //nolint:gosec // 扫描容器读取
	diffs, err := DiffIDs(img)
	if err != nil {
		return err
	}
	meta.BaseDiffIDs = diffs[:min(first, len(diffs))]
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := writePublic(filepath.Join(a.checked, CheckedMeta), raw); err != nil {
		return err
	}
	if !smoke {
		return nil
	}
	dir := filepath.Join(a.checked, SmokeDir)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // 冒烟容器读取
		return err
	}
	if err := writePublic(filepath.Join(dir, "smoke.sh"), []byte(SmokeScript(SpecEnvNames(a.spec)))); err != nil {
		return err
	}
	return writePublic(filepath.Join(dir, "Dockerfile"), []byte(SmokeDockerfile()))
}

// SmokeDockerfile 是冒烟检查的 Dockerfile：在最终镜像上以 agent 用户、无网络运行冒烟脚本（不导出任何产物）。
func SmokeDockerfile() string {
	return "FROM smoke\n" +
		"USER " + SmokeUser + "\n" +
		"ENV HOME=/tmp\n" +
		"WORKDIR /tmp\n" +
		"RUN --network=none --mount=type=bind,source=smoke.sh,target=/run/opengent-smoke.sh [\"/bin/sh\", \"/run/opengent-smoke.sh\"]\n"
}

// prepareScanDBs 下载漏洞库到 TrivyDir；失败时只记录（扫描以"漏洞库不可用"失败，由控制面阻断）。
func prepareScanDBs(ctx context.Context, a stepArgs, log io.Writer) {
	for _, k := range []struct {
		kind  ScanDBKind
		repos []string
	}{{VulnDB, a.request.DBRepositories}, {JavaDB, a.request.JavaDBRepositories}} {
		if len(k.repos) == 0 {
			continue
		}
		dir := filepath.Join(a.trivy, k.kind.Kind)
		if a.trivyCache != "" {
			if meta, ok := ReadScanDBMeta(dir, k.kind); ok && meta.NextUpdate.After(time.Now().UTC()) {
				_, _ = fmt.Fprintf(log, "[prepare] reusing cached %s vulnerability database (updated %s)\n", k.kind.Kind, meta.UpdatedAt.UTC().Format(time.RFC3339))
				continue
			}
		}
		for i, repo := range k.repos {
			_, _ = fmt.Fprintf(log, "[prepare] downloading the %s vulnerability database from %s\n", k.kind.Kind, repo)
			reg := Registry{Proxy: a.dbReg.Proxy, Transport: a.dbReg.Transport}
			if a.request.DBServer != "" && RegistryHost(repo) == a.request.DBServer {
				reg.Token = a.dbReg.Token
			}
			err := retry(ctx, min(a.wait, time.Minute), log, "prepare", func(ctx context.Context) error {
				return DownloadScanDB(ctx, k.kind, repo, reg, a.trivy, dir)
			})
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return
			}
			next := ""
			if i+1 < len(k.repos) {
				next = k.repos[i+1]
			}
			_, _ = io.WriteString(log, ScanDBSourceFailure("prepare", k.kind, repo, next, err, a.dbReg.Token))
		}
	}
}

func cacheKey(ref, platform string) string {
	sum := sha256.Sum256([]byte(ref + "\x00" + platform))
	return fmt.Sprintf("%x", sum[:])
}

func cachedBase(root, ref, platform string) (Base, error) {
	dir := filepath.Join(root, "base", cacheKey(ref, platform))
	img, err := openLayoutImage(filepath.Join(dir, Layout), filepath.Join(dir, Digest))
	if err != nil {
		return Base{}, err
	}
	mf, err := img.Manifest()
	if err != nil {
		return Base{}, err
	}
	b := Base{}
	raw, err := os.ReadFile(filepath.Join(dir, Digest)) //nolint:gosec // trusted persistent cache
	if err != nil {
		return Base{}, err
	}
	b.Digest = strings.TrimSpace(string(raw))
	if b.Digest == "" {
		return Base{}, errors.New("cached base image digest is empty")
	}
	for _, l := range mf.Layers {
		b.Layers = append(b.Layers, l.Digest.String())
	}
	return b, nil
}

func activateBaseCache(baseDir, root, ref, platform string, b Base) error {
	cacheDir := filepath.Join(root, "base", cacheKey(ref, platform))
	if err := os.MkdirAll(baseDir, 0o755); err != nil { //nolint:gosec // trusted build volume
		return err
	}
	_ = os.Remove(filepath.Join(baseDir, Layout))
	if err := os.Symlink(filepath.Join(cacheDir, Layout), filepath.Join(baseDir, Layout)); err != nil {
		return err
	}
	return writePublic(filepath.Join(baseDir, Digest), []byte(b.Digest))
}

func storeBaseCache(root, ref, platform string, img v1.Image, b Base) error {
	if err := os.MkdirAll(filepath.Join(root, "base"), 0o755); err != nil { //nolint:gosec // trusted build volume
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Join(root, "base"), ".download-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if _, err := writeLayout(filepath.Join(tmp, Layout), img); err != nil {
		return err
	}
	if err := writePublic(filepath.Join(tmp, Digest), []byte(b.Digest)); err != nil {
		return err
	}
	dst := filepath.Join(root, "base", cacheKey(ref, platform))
	if err := os.Rename(tmp, dst); err != nil {
		if _, statErr := os.Stat(filepath.Join(dst, Layout)); statErr == nil {
			return nil // another build populated the same digest concurrently
		}
		return err
	}
	return nil
}

// openUntrusted 打开不可信容器写下的普通文件（目录与文件都不能是链接）。
func openUntrusted(dir, file string) (*os.File, error) {
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return nil, errors.New("missing")
	}
	p := filepath.Join(dir, file)
	if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("missing")
	}
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // 路径固定
}

func openLayoutImage(dir, digestFile string) (v1.Image, error) {
	raw, err := os.ReadFile(digestFile) //nolint:gosec // 受信步骤写下的文件
	if err != nil {
		return nil, err
	}
	h, err := v1.NewHash(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, err
	}
	idx, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		return nil, err
	}
	return idx.Image(h)
}

// check 解包并检查产物（plan 2.3），规范化后写出最终镜像与冒烟上下文。
func check(ctx context.Context, a stepArgs, log io.Writer) error {
	_, _ = fmt.Fprintf(log, "[check] checking the image configuration, platform components and accounts\n")
	f, err := openUntrusted(filepath.Join(a.work, WorkOut), OutputFile)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the build produced no image")
	}
	dir := filepath.Join(a.scratch, "output")
	err = ExtractOCILayout(bufio.NewReader(f), dir, a.maxOutput)
	_ = f.Close()
	switch {
	case errors.Is(err, ErrOutputTooLarge):
		return Fail(domain.BuildRejected, domain.BuildErrImageTooLarge, "the image is larger than the build disk limit")
	case err != nil:
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the build output: %v", err)
	}
	idx, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the build output: %v", err)
	}
	im, err := idx.IndexManifest()
	if err != nil || len(im.Manifests) != 1 {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the build output must contain exactly one image")
	}
	built, err := idx.Image(im.Manifests[0].Digest)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the built image: %v", err)
	}
	baseImg, err := openLayoutImage(filepath.Join(a.base, Layout), filepath.Join(a.base, Digest))
	if err != nil {
		return fmt.Errorf("open the base image: %w", err)
	}
	baseMf, err := baseImg.Manifest()
	if err != nil {
		return err
	}
	baseLayers := make([]string, 0, len(baseMf.Layers))
	for _, l := range baseMf.Layers {
		baseLayers = append(baseLayers, l.Digest.String())
	}
	_, _, first, err := ImageLayers(built, baseLayers)
	if err != nil {
		return err
	}
	bidx, err := BaseIndex(ctx, baseImg)
	if err != nil {
		return fmt.Errorf("index the base image: %w", err)
	}
	res, err := CheckImage(ctx, baseImg, bidx, built, first, a.scratch, log)
	var rej *ImageRejected
	switch {
	case errors.As(err, &rej):
		return Fail(domain.BuildRejected, rej.V.Code, "%s", strings.TrimSpace(rej.V.Path+" "+rej.V.Message))
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "check the image: %v", err)
	}
	layers, added, first, err := ImageLayers(res.Image, baseLayers)
	if err != nil {
		return err
	}
	if limit := a.request.MaxAddedBytes; limit > 0 && added > limit {
		return Fail(domain.BuildRejected, domain.BuildErrImageTooLarge, "the added layers (%d bytes) exceed the limit of %d bytes", added, limit)
	}
	if err := writeChecked(a, res.Image, CheckMeta{Layers: layers, AddedBytes: added, Stripped: res.Stripped}, first, true); err != nil {
		return fmt.Errorf("write the checked image: %w", err)
	}
	_, _ = fmt.Fprintf(log, "[check] the image passed the structural checks (%d new layers, %d bytes)\n", len(layers)-first, added)
	return nil
}

// scanResult 读取扫描步骤的退出状态与报告。扫描失败时返回 ok = false 的结果（控制面按扫描失败阻断，可重新扫描）。
func scanResult(a stepArgs, baseDiffIDs []string, log io.Writer) *tunnelv1.ImageScanResult {
	failed := func(msg string) *tunnelv1.ImageScanResult {
		_, _ = fmt.Fprintf(log, "[scan] scan failed: %s\n", msg)
		return &tunnelv1.ImageScanResult{Ok: false, Error: msg}
	}
	meta, ok := ReadScanDBMeta(filepath.Join(a.trivy, VulnDB.Kind), VulnDB)
	exitRaw := ""
	if f, err := openUntrusted(a.scan, ScanExit); err == nil {
		b, _ := io.ReadAll(io.LimitReader(f, 64))
		_ = f.Close()
		exitRaw = strings.TrimSpace(string(b))
	}
	switch {
	case !ok || exitRaw == "nodb":
		return failed("the vulnerability database is not available")
	case exitRaw != "0":
		return failed("the scanner failed")
	}
	f, err := openUntrusted(a.scan, ScanReport)
	if err != nil {
		return failed("the scanner failed")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxScanReport+1))
	_ = f.Close()
	if err != nil || len(raw) > maxScanReport {
		return failed("the scan report could not be read")
	}
	res, err := ParseTrivyReport(raw, baseDiffIDs)
	if err != nil {
		return failed("the scan report could not be read")
	}
	_, javaOK := ReadScanDBMeta(filepath.Join(a.trivy, JavaDB.Kind), JavaDB)
	res.DbUpdatedAt, res.JavaDb = meta.UpdatedAt.UTC().Format(time.RFC3339), javaOK
	if !javaOK {
		_, _ = fmt.Fprintf(log, "[scan] the Java index database is not available; Java archives were not scanned\n")
	}
	added := 0
	for _, v := range res.GetVulnerabilities() {
		if !v.GetBase() {
			added++
		}
	}
	_, _ = fmt.Fprintf(log, "[scan] %d vulnerabilities (%d in added layers), database updated at %s\n", res.GetTotal(), added, res.GetDbUpdatedAt())
	return res
}

func publish(ctx context.Context, a stepArgs, log io.Writer) error {
	if a.nonce == "" {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the build inputs are incomplete")
	}
	raw, err := os.ReadFile(filepath.Join(a.checked, CheckedMeta)) //nolint:gosec // 受信步骤写下的文件
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the checked image is missing")
	}
	var meta CheckMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the check result is invalid")
	}
	img, err := openLayoutImage(filepath.Join(a.checked, Layout), filepath.Join(a.checked, Digest))
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "open the checked image: %v", err)
	}
	d, err := img.Digest()
	if err != nil {
		return err
	}
	st := &tunnelv1.ImageBuildStatus{Phase: domain.BuildBuilt, AddedBytes: meta.AddedBytes, StrippedFiles: meta.Stripped, ImageDigest: d.String()}
	for _, l := range meta.Layers {
		st.Layers = append(st.Layers, &tunnelv1.ImageLayer{Digest: l.Digest, Size: l.Size, Base: l.Base})
	}
	st.Scan = scanResult(a, meta.BaseDiffIDs, log)
	if a.request.RescanImage == "" {
		_, _ = fmt.Fprintf(log, "[publish] checking the image storage quota\n")
		if a.request.StorageLimited {
			if n := StorageNewBytes(meta.Layers, a.request.StoredLayers); n > a.request.StorageRemainingBytes {
				return Fail(domain.BuildRejected, domain.BuildErrQuotaExceeded,
					"pushing %d new bytes would exceed the image storage quota (%d bytes left)", n, max(a.request.StorageRemainingBytes, 0))
			}
		}
		tag, err := name.NewTag(a.repository + ":" + a.tag)
		if err != nil {
			return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "invalid push target")
		}
		newLayers := 0
		for _, l := range meta.Layers {
			if !l.Base {
				newLayers++
			}
		}
		_, _ = fmt.Fprintf(log, "[publish] pushing %s (%d new layers, %d bytes)\n", tag.String(), newLayers, meta.AddedBytes)
		err = retry(ctx, min(a.wait, time.Minute), log, "publish", func(ctx context.Context) error { return remote.Write(tag, img, a.push.options(ctx)...) })
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "push the image: %v", Redact(err.Error(), a.push.Token))
		}
		_, _ = fmt.Fprintf(log, "[publish] pushed %s@%s\n", a.repository, st.GetImageDigest())
	} else {
		ref, err := name.NewDigest(a.request.RescanImage)
		if err != nil || ref.DigestStr() != st.GetImageDigest() {
			return Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the rescanned image does not match its digest")
		}
	}
	lines, err := ResultLines(a.nonce, st)
	if err != nil {
		return err
	}
	for _, l := range lines {
		_, _ = fmt.Fprintln(log, l)
	}
	return nil
}
