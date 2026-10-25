package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// InstanceLogSettings 是平台的实例日志设置（platform_settings.instance_logs，第 228 项）。零值即默认值：日志按 R12 原样返回。
type InstanceLogSettings struct {
	// RedactSecrets 在返回实例日志前替换格式已知的 Key 与令牌（RedactSecrets），只是尽力而为的额外一层。
	RedactSecrets bool `json:"redact_secrets"`
}

// ParseInstanceLogSettings 解析存储的设置，缺少的键取默认值。
func ParseInstanceLogSettings(raw []byte) (InstanceLogSettings, error) {
	var s InstanceLogSettings
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return InstanceLogSettings{}, fmt.Errorf("parse instance log settings: %w", err)
	}
	return s, nil
}

// JSON 返回存储用的 JSON。
func (s InstanceLogSettings) JSON() []byte {
	raw, _ := json.Marshal(s) // 只含基本类型字段，不会失败
	return raw
}

// RedactedMarker 替换日志中识别出的密钥。
const RedactedMarker = "[REDACTED]"

// tokenPrefix 是固定前缀格式之前允许的位置：单词边界，或紧跟在 URL 编码的字符（如 key%3Dsk-…）之后（第 333 项）——%3D 的
// "D" 与前缀之间没有单词边界。作为第一个分组保留在输出中。
const tokenPrefix = `(\b|%[0-9A-Fa-f]{2})` //nolint:gosec // G101: a regular expression, not a credential

// tok 编译带固定前缀的格式：第一个分组是 tokenPrefix（保留），第二个分组是密钥。
func tok(pattern string) *regexp.Regexp { return regexp.MustCompile(tokenPrefix + `(` + pattern + `)`) }

// secretAssignmentNames 是通用赋值规则识别的键名结尾（db_password=、"client_secret":、AWS_SECRET_ACCESS_KEY= 等）。
const secretAssignmentNames = `[A-Za-z0-9_.\-]*(?:password|passwd|passphrase|secret|secret[_\-]?access[_\-]?key|api[_\-]?key|access[_\-]?token|auth[_\-]?token|refresh[_\-]?token|private[_\-]?key)` //nolint:gosec // G101: key names of a regular expression, not a credential

// logSecretPatterns 是格式已知的 Key 与令牌（第 228、333 项）。只认带固定前缀、固定结构或明确键名的格式，避免把普通的长 ID、摘要误判为
// 密钥；格式未知的密钥挡不住。带分组的模式只替换第二个分组（保留 "Bearer " 之类的前缀与 URL 的 "@" 之后部分，便于排障）。全部是 RE2
// （线性时间，没有回溯）。
var logSecretPatterns = []*regexp.Regexp{
	// Anthropic、OpenAI（含 sk-proj- / sk-svcacct- / sk-admin-）以及沿用 sk- 前缀的兼容供应商。
	tok(`sk-[A-Za-z0-9][A-Za-z0-9_\-]{19,}`),
	// GitHub 令牌。
	tok(`gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}`),
	// GitLab 个人令牌。
	tok(`glpat-[A-Za-z0-9_\-]{20,}`),
	// AWS 访问密钥 ID。
	regexp.MustCompile(tokenPrefix + `((?:AKIA|ASIA)[0-9A-Z]{16})\b`),
	// Google API Key。
	tok(`AIza[0-9A-Za-z_\-]{35}`),
	// Slack 令牌。
	tok(`xox[abposr]-[A-Za-z0-9\-]{10,}`),
	// Hugging Face 令牌。
	tok(`hf_[A-Za-z0-9]{30,}`),
	// JWT（三段 base64url，前两段以 eyJ 开头）。
	tok(`eyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`),
	// OpenGent 的模型 API Key（ogvk.<key_id>.<secret>）与不透明令牌（ogt_、ogr_、ogi_、ogn_、ogs_、ogsa_、ogv_）。
	tok(`ogvk\.[A-Za-z0-9_]+\.[A-Za-z0-9_\-]{20,}`),
	tok(`og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_\-]{20,}`),
	// npm 令牌与 .npmrc 的 _authToken。
	regexp.MustCompile(tokenPrefix + `(npm_[A-Za-z0-9]{36})\b`),
	regexp.MustCompile(`(_authToken\s*=\s*)([^\s"']+)`),
	// Authorization 头里的 Bearer / Basic 凭据（任意格式）。
	regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/\-]{16,}=*)`),
	// Authorization 头的其他写法：Token / Digest / ApiKey 等方案或没有方案（第 333 项）；已替换的 Bearer / Basic 不再匹配。
	regexp.MustCompile(`(?i)(\bauthorization["']?\s*[:=]\s*["']?(?:[A-Za-z][A-Za-z0-9\-]*\s+)?)([A-Za-z0-9._~+/\-]{16,}=*)`),
	// AWS Secret Access Key（环境变量、凭据文件与 JSON 中的 aws_secret_access_key / SecretAccessKey 后的 40 个字符，第 333 项）。
	regexp.MustCompile(`(?i)((?:aws_?)?secret_?access_?key["']?\s*[:=]\s*["']?)([A-Za-z0-9/+=]{40})`),
	// 通用的密码 / 密钥赋值（第 333 项）：name=value（值到空白、引号、&、逗号或分号为止）与 JSON 的 "name": "value"。
	// 值以 "[" 开头时不匹配（已被前面的规则替换为标记）。
	regexp.MustCompile(`(?i)(\b` + secretAssignmentNames + `\s*=\s*["']?)([^\s"'&,;\[][^\s"'&,;]*)`),
	regexp.MustCompile(`(?i)("` + secretAssignmentNames + `"\s*:\s*")((?:[^"\\\[]|\\.)(?:[^"\\]|\\.)*)`),
	// URL 中的密码（scheme://user:password@host）。
	regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.\-]*://[^/\s:@]+:)([^/\s@]+)(@)`),
	// PEM 私钥块：同一行内（JSON 中以 \n 转义的整块）替换到结束行为止；没有结束行时替换到行尾，后续行由 RedactLines 继续替换。
	pemPrivateKey,
}

// pemPrivateKey 匹配 PEM 私钥的起始行到结束行（同一行内）或行尾。
var pemPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

// pemPrivateKeyEnd 匹配 PEM 私钥的结束行。
var pemPrivateKeyEnd = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)

// pemOpen 报告 line（替换前）是否以未结束的 PEM 私钥块结尾：最后一个起始行之后没有结束行。
func pemOpen(line string) bool {
	locs := pemBegin.FindAllStringIndex(line, -1)
	if len(locs) == 0 {
		return false
	}
	return !pemPrivateKeyEnd.MatchString(line[locs[len(locs)-1][1]:])
}

var pemBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)

// RedactLines 按顺序替换多行日志（第 228、333 项）：每行按 RedactSecrets 处理；PEM 私钥块跨行时，起始行之后直到结束行的各行整行
// 替换为 RedactedMarker（整块计一次）。返回替换总次数。
func RedactLines(lines []string) int {
	total := 0
	inPEM := false
	for i, line := range lines {
		if inPEM {
			if loc := pemPrivateKeyEnd.FindStringIndex(line); loc != nil {
				rest, n := RedactSecrets(line[loc[1]:])
				lines[i] = RedactedMarker + rest
				total += n
				inPEM = pemOpen(line[loc[1]:])
				continue
			}
			lines[i] = RedactedMarker
			continue
		}
		open := pemOpen(line)
		var n int
		lines[i], n = RedactSecrets(line)
		total += n
		inPEM = open
	}
	return total
}

// RedactSecrets 把 line 中格式已知的 Key 与令牌替换为 RedactedMarker，返回替换后的行与替换次数（第 228 项）。
func RedactSecrets(line string) (string, int) {
	n := 0
	for _, re := range logSecretPatterns {
		locs := re.FindAllStringSubmatchIndex(line, -1)
		if locs == nil {
			continue
		}
		var b strings.Builder
		last := 0
		for _, loc := range locs {
			// 没有分组时替换整个匹配；有分组时只替换第二个分组（第一个、第三个分组保留）。
			from, to := loc[0], loc[1]
			if len(loc) >= 6 {
				from, to = loc[4], loc[5]
			}
			if from < 0 || strings.HasPrefix(line[from:to], placeholderPrefix) {
				continue
			}
			b.WriteString(line[last:from])
			b.WriteString(RedactedMarker)
			last = to
			n++
		}
		b.WriteString(line[last:])
		line = b.String()
	}
	return line, n
}

// placeholderPrefix 是实例内的占位凭据（og-ph-…，凭据代换，D-057）：不是密钥，保留便于排障。
const placeholderPrefix = "og-ph-"
