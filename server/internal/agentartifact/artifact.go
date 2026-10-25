// Package agentartifact 是 Agent 制品（Agent Package，PRD §9.3）的格式、校验、解压与 npm 组装
// （plan-execution-runtime.md 6.1）。控制面用它拉取与校验制品，Node Agent 用它解压到节点缓存，Runtime Agent 用它核对清单。
//
// 制品是一个 tar.gz：
//
//	node_modules/<包名>/…        主包与匹配平台的依赖（不执行安装脚本）
//	opengent-package.json        清单（Manifest）
//	opengent-entry -> <入口>     指向入口命令的相对符号链接
//
// 只允许目录、普通文件与不越出制品目录的相对符号链接；不允许绝对路径、..、硬链接与设备文件。
package agentartifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/objectstore"
)

const (
	// ManifestName 是制品根目录中的清单文件名。
	ManifestName = "opengent-package.json"
	// EntryLink 是指向清单入口命令的符号链接名。
	EntryLink = "opengent-entry"
	// Format 是当前支持的制品清单格式版本。
	Format = 1
)

// 大小上限：压缩后的制品、解压后的总大小、单个文件与条目数。
const (
	// MaxArchiveBytes 是下载的压缩制品大小上限。
	MaxArchiveBytes int64 = 1 << 30
	// MaxUnpackedBytes 是制品内全部普通文件的大小总上限。
	MaxUnpackedBytes int64 = 4 << 30
	// MaxFileBytes 是制品中单个普通文件的大小上限。
	MaxFileBytes int64 = 2 << 30
	// MaxEntries 是制品内可接受的条目数上限。
	MaxEntries       = 200_000
	maxManifestBytes = 1 << 20
)

// Platforms 是支持的平台（与 ACP 的 binary 制品一致）。
var Platforms = []string{"linux-x64", "linux-arm64"}

// ValidPlatform 报告 p 是否为支持的平台。
func ValidPlatform(p string) bool { return slices.Contains(Platforms, p) }

// Manifest 是制品清单。Entry 是入口命令相对制品根目录的路径。
type Manifest struct {
	Format   int      `json:"format"`
	Agent    string   `json:"agent"`
	Version  string   `json:"version"`
	Platform string   `json:"platform"`
	Entry    string   `json:"entry"`
	Sources  []Source `json:"sources,omitempty"`
}

// Source 是组成制品的一个 npm 包（安装目录名、实际包名、版本与 integrity）。
type Source struct {
	Dir       string `json:"dir"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Integrity string `json:"integrity,omitempty"`
}

var (
	keyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidSHA256 报告 s 是否为 64 位小写十六进制。
func ValidSHA256(s string) bool { return sha256Pattern.MatchString(s) }

// Validate 校验清单的字段。
func (m Manifest) Validate() error {
	switch {
	case m.Format != Format:
		return fmt.Errorf("unsupported manifest format %d", m.Format)
	case !keyPattern.MatchString(m.Agent):
		return fmt.Errorf("invalid agent %q", m.Agent)
	case !versionPattern.MatchString(m.Version):
		return fmt.Errorf("invalid version %q", m.Version)
	case !ValidPlatform(m.Platform):
		return fmt.Errorf("invalid platform %q", m.Platform)
	case !RelativeInside(m.Entry) || m.Entry == ManifestName || m.Entry == EntryLink:
		return fmt.Errorf("invalid entry %q", m.Entry)
	}
	return nil
}

// Expect 校验清单与期望的 Agent、版本、平台一致。
func (m Manifest) Expect(agent, version, platform string) error {
	if m.Agent != agent || m.Version != version || m.Platform != platform {
		return fmt.Errorf("manifest is for %s %s %s, want %s %s %s", m.Agent, m.Version, m.Platform, agent, version, platform)
	}
	return nil
}

// ParseManifest 解析并校验清单。
func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("decode %s: %w", ManifestName, err)
	}
	return m, m.Validate()
}

// RelativeInside 判断 p 是不含 .. 的规范相对路径。
func RelativeInside(p string) bool {
	if p == "" || len(p) > 1024 || path.IsAbs(p) || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

// ObjectKey 返回制品在对象存储中的键（平台作用域、按 SHA-256 内容寻址）。
func ObjectKey(sha256 string) (string, error) {
	if !ValidSHA256(sha256) {
		return "", errors.New("invalid sha256")
	}
	return objectstore.PlatformScope().Key("agent-artifacts", "sha256", sha256+".tar.gz")
}

// ObjectPrefix 返回制品对象在对象存储中的前缀（平台作用域，回收任务按它列出对象）。
func ObjectPrefix() string {
	p, _ := objectstore.PlatformScope().Key("agent-artifacts", "sha256") // 固定的合法段，不会失败
	return p
}

// SHA256FromObjectKey 从制品对象的键中取出 SHA-256；不是制品对象的键时返回 false。
func SHA256FromObjectKey(key string) (string, bool) {
	sha, ok := strings.CutPrefix(key, ObjectPrefix()+"/")
	if !ok {
		return "", false
	}
	sha, ok = strings.CutSuffix(sha, ".tar.gz")
	if !ok || !ValidSHA256(sha) {
		return "", false
	}
	return sha, true
}

// EntryFromTemplate 把入口模板中的 {platform} 替换为平台名并校验。
func EntryFromTemplate(tmpl, platform string) (string, error) {
	entry := strings.ReplaceAll(tmpl, "{platform}", platform)
	if !RelativeInside(entry) || !strings.HasPrefix(entry, "node_modules/") {
		return "", fmt.Errorf("invalid entry template %q", tmpl)
	}
	return entry, nil
}
