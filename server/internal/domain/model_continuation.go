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
	// MaxContinuationTTL 是跨进程模型会话续接绑定允许保留的最长期限。
	MaxContinuationTTL = 30 * 24 * time.Hour
	// MaxResponseIDLen 是响应 ID（previous_response_id 与登记绑定的回复 ID）的长度上限，只防滥用：绑定只保存哈希，长度不影响
	// 存储。中继的 Responses ID 可以很长（实测 425 字符，内含编码的路由信息），上限留足余量；更长的 previous_response_id 按
	// 请求不合法拒绝，更长的回复 ID 不登记（Gateway 记 Debug 日志，不含 ID）。
	MaxResponseIDLen = 4096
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
