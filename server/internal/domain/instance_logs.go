package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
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

// logSecretPatterns 是格式已知的 Key 与令牌（第 228 项）。只认带固定前缀或固定结构的格式，避免把普通的长 ID、摘要误判为密钥；
// 格式未知的密钥挡不住。带分组的模式只替换第二个分组（保留 "Bearer " 之类的前缀与 URL 的 "@" 之后部分，便于排障）。
var logSecretPatterns = []*regexp.Regexp{
	// Anthropic、OpenAI（含 sk-proj- / sk-svcacct- / sk-admin-）以及沿用 sk- 前缀的兼容供应商。
	regexp.MustCompile(`\bsk-[A-Za-z0-9][A-Za-z0-9_\-]{19,}`),
	// GitHub 令牌。
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,})`),
	// GitLab 个人令牌。
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}`),
	// AWS 访问密钥 ID。
	regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	// Google API Key。
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`),
	// Slack 令牌。
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}`),
	// Hugging Face 令牌。
	regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}`),
	// JWT（三段 base64url，前两段以 eyJ 开头）。
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`),
	// OpenGent 的模型 API Key（ogvk.<key_id>.<secret>）与不透明令牌（ogt_、ogr_、ogi_、ogn_、ogs_、ogsa_、ogv_）。
	regexp.MustCompile(`\bogvk\.[A-Za-z0-9_]+\.[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\bog(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_\-]{20,}`),
	// Authorization 头里的 Bearer / Basic 凭据（任意格式）。
	regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/\-]{16,}=*)`),
	// npm 令牌与 .npmrc 的 _authToken。
	regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`),
	regexp.MustCompile(`(_authToken\s*=\s*)([^\s"']+)`),
	// URL 中的密码（scheme://user:password@host）。
	regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.\-]*://[^/\s:@]+:)([^/\s@]+)(@)`),
	// PEM 私钥的起始行（正文按行写入时其余行无法识别，至少标出这一行）。
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
}

// RedactSecrets 把 line 中格式已知的 Key 与令牌替换为 RedactedMarker，返回替换后的行与替换次数（第 228 项）。
func RedactSecrets(line string) (string, int) {
	n := 0
	for _, re := range logSecretPatterns {
		line = re.ReplaceAllStringFunc(line, func(m string) string {
			n++
			if re.NumSubexp() == 0 {
				return RedactedMarker
			}
			sub := re.FindStringSubmatch(m)
			out := sub[1] + RedactedMarker
			if len(sub) > 3 {
				out += sub[3]
			}
			return out
		})
	}
	return line, n
}
