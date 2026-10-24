package auth

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestVirtualKeyTokenFormat(t *testing.T) {
	id := ids.New(ids.ModelVirtualKey)
	token, hash, last4, err := NewVirtualKeyToken(id)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "ogvk" || parts[1] != id {
		t.Fatalf("token %q", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(raw) != 32 {
		t.Fatalf("secret must be 256-bit unpadded base64url: %v %d", err, len(raw))
	}
	if hash != HashToken(token) || len(hash) != 64 || last4 != token[len(token)-4:] {
		t.Fatalf("hash %q last4 %q", hash, last4)
	}
	if got, ok := ParseVirtualKeyToken(token); !ok || got != id {
		t.Fatalf("parse = %q %v", got, ok)
	}
	again, _, _, _ := NewVirtualKeyToken(id)
	if again == token {
		t.Fatal("two tokens for the same key must differ")
	}
	if _, _, _, err := NewVirtualKeyToken("usr_x"); err == nil {
		t.Fatal("a non-mvk id must be rejected")
	}
}

func TestParseVirtualKeyTokenRejectsMalformed(t *testing.T) {
	id := ids.New(ids.ModelVirtualKey)
	good, _, _, _ := NewVirtualKeyToken(id)
	secret := strings.Split(good, ".")[2]
	for name, tok := range map[string]string{
		"empty":         "",
		"prefix":        "ogvx." + id + "." + secret,
		"two parts":     "ogvk." + id,
		"four parts":    good + ".x",
		"bad id":        "ogvk.mvk_notaulid." + secret,
		"other kind":    "ogvk." + ids.New(ids.APIToken) + "." + secret,
		"short secret":  "ogvk." + id + "." + secret[:42],
		"long secret":   "ogvk." + id + "." + secret + "A",
		"padded":        "ogvk." + id + "." + secret[:40] + "===",
		"bad alphabet":  "ogvk." + id + "." + strings.Repeat("+", 43),
		"too long":      good + strings.Repeat("A", MaxVirtualKeyLength),
		"personal":      "ogt_" + secret,
		"bearer prefix": "Bearer " + good,
	} {
		if _, ok := ParseVirtualKeyToken(tok); ok {
			t.Errorf("%s: %q accepted", name, tok)
		}
	}
}

func TestVirtualKeyMatchesConstantTime(t *testing.T) {
	id := ids.New(ids.ModelVirtualKey)
	token, hash, _, _ := NewVirtualKeyToken(id)
	if !VirtualKeyMatches(token, hash) {
		t.Fatal("the issued token must match its hash")
	}
	other, _, _, _ := NewVirtualKeyToken(id)
	if VirtualKeyMatches(other, hash) {
		t.Fatal("a token with the right id and a wrong secret must not match")
	}
	for _, stored := range []string{"", "abc", hash[:63], hash + "0", strings.ToUpper(hash)} {
		if VirtualKeyMatches(token, stored) {
			t.Fatalf("stored hash %q must not match", stored)
		}
	}
}
