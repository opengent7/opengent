package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
	"unicode"
)

const (
	DefaultContinuationTTL = 7 * 24 * time.Hour
	MinContinuationTTL     = time.Hour
	MaxContinuationTTL     = 30 * 24 * time.Hour
	MaxResponseIDLen       = 4096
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
