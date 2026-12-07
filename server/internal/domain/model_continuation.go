package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
	"unicode"
)

// OpenAI previous_response_id 强绑定原连接、账户与发布版本，禁止切换或回退。
const (
	DefaultContinuationTTL = 7 * 24 * time.Hour
	MinContinuationTTL     = time.Hour
	MaxContinuationTTL     = 30 * 24 * time.Hour
	// 中继 Responses ID 实测可达 425 字符（含路由信息），留足余量勿随意收窄；超长则拒绝/不登记。
	MaxResponseIDLen = 4096
	// 域隔离前缀，变更将使现存绑定失效。
	continuationHashDomain = "opengent-model-continuation-v1\x00"
	ContinuationRefPrefix  = "sha256:"
)

func ValidContinuationTTL(ttl time.Duration) bool {
	return ttl >= MinContinuationTTL && ttl <= MaxContinuationTTL
}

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

// 响应 ID 可从上游取回回复正文，落库与日志严禁保存原文，只存域隔离哈希。
func ContinuationHash(responseID string) string {
	sum := sha256.Sum256([]byte(continuationHashDomain + responseID))
	return hex.EncodeToString(sum[:])
}

func ContinuationRef(responseID string) string {
	if responseID == "" {
		return ""
	}
	return ContinuationRefPrefix + ContinuationHash(responseID)
}

func ContinuationExpiry(created time.Time, ttl time.Duration) time.Time {
	return created.UTC().Add(ttl)
}

func ContinuationLive(expires, now time.Time) bool {
	return now.Before(expires)
}
