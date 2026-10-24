package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
	"unicode"
)

// 有状态 continuation 的绑定（plan-model-gateway-plugins.md §4.4、§5.2）：OpenAI Responses 的 previous_response_id 指向上游保存的
// 一次回复，只有产生它的连接（以及自有连接的那个账户）能继续。模型网关在回复可被继续时登记绑定（响应 ID 只存哈希），之后带
// previous_response_id 的请求只发往绑定的连接与发布版本，不切换、不回退到最新版本。
const (
	// DefaultContinuationTTL 是绑定的默认有效期（用户待确认第 188 项）：短于 OpenAI 保存回复的 30 天。
	DefaultContinuationTTL = 7 * 24 * time.Hour
	// MinContinuationTTL / MaxContinuationTTL 是配置 model_gateway.continuation_ttl 的取值范围；上限是上游保存回复的期限。
	MinContinuationTTL = time.Hour
	MaxContinuationTTL = 30 * 24 * time.Hour
	// MaxResponseIDLen 是 previous_response_id 的长度上限；更长的不是任何上游的响应 ID，按请求不合法拒绝。
	MaxResponseIDLen = 256
	// continuationHashDomain 让绑定的哈希只在这里有意义（与其他用途的 SHA-256 摘要不可互换）。
	continuationHashDomain = "opengent-model-continuation-v1\x00"
	// ContinuationRefPrefix 是账本 backend_request_id 中响应 ID 哈希的前缀（可被继续的 Responses 回复不保存响应 ID 原文）。
	ContinuationRefPrefix = "sha256:"
)

// ValidContinuationTTL 报告 ttl 是否在允许的范围内。
func ValidContinuationTTL(ttl time.Duration) bool {
	return ttl >= MinContinuationTTL && ttl <= MaxContinuationTTL
}

// ValidResponseID 报告 id 能否作为 previous_response_id：非空、不超过 MaxResponseIDLen 字节、可打印且没有空白。
func ValidResponseID(id string) bool {
	if id == "" || len(id) > MaxResponseIDLen {
		return false
	}
	for _, r := range id {
		if r == unicode.ReplacementChar || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// ContinuationHash 是响应 ID 的哈希（64 位小写十六进制）：绑定只按它查找，数据库与日志中没有响应 ID 原文。响应 ID 是上游
// 读取已保存回复的句柄，原文落库等于保存了会话正文的取回凭据。
func ContinuationHash(responseID string) string {
	sum := sha256.Sum256([]byte(continuationHashDomain + responseID))
	return hex.EncodeToString(sum[:])
}

// ContinuationRef 是账本中代替响应 ID 原文的引用（ContinuationRefPrefix + ContinuationHash），可与绑定对应；id 为空时为空。
func ContinuationRef(responseID string) string {
	if responseID == "" {
		return ""
	}
	return ContinuationRefPrefix + ContinuationHash(responseID)
}

// ContinuationExpiry 是 created 时登记、有效期 ttl 的绑定的失效时间（UTC）。
func ContinuationExpiry(created time.Time, ttl time.Duration) time.Time {
	return created.UTC().Add(ttl)
}

// ContinuationLive 报告失效时间为 expires 的绑定在 now 是否仍然有效（到期即失效）。
func ContinuationLive(expires, now time.Time) bool {
	return now.Before(expires)
}
