package secret

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	b, err := New(k)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpen(t *testing.T) {
	b := newBox(t)
	ct, err := b.Seal([]byte("client-secret-value"), "tenant_sso:tnt_1")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("client-secret-value")) {
		t.Fatal("ciphertext must not contain the plaintext")
	}
	pt, err := b.Open(ct, "tenant_sso:tnt_1")
	if err != nil || string(pt) != "client-secret-value" {
		t.Fatalf("open: %q %v", pt, err)
	}
	ct2, _ := b.Seal([]byte("client-secret-value"), "tenant_sso:tnt_1")
	if bytes.Equal(ct, ct2) {
		t.Fatal("each seal must use fresh keys and nonces")
	}
}

func TestOpenRejectsTamperingAndWrongContext(t *testing.T) {
	b := newBox(t)
	ct, _ := b.Seal([]byte("s3cret"), "tenant_sso:tnt_1")
	if _, err := b.Open(ct, "tenant_sso:tnt_2"); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong purpose: %v", err)
	}
	if _, err := newBox(t).Open(ct, "tenant_sso:tnt_1"); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong master key: %v", err)
	}
	for _, i := range []int{0, 5, len(ct) - 1} {
		bad := append([]byte{}, ct...)
		bad[i] ^= 1
		if _, err := b.Open(bad, "tenant_sso:tnt_1"); !errors.Is(err, ErrDecrypt) {
			t.Errorf("tampered byte %d: %v", i, err)
		}
	}
	if _, err := b.Open(ct[:10], "tenant_sso:tnt_1"); !errors.Is(err, ErrDecrypt) {
		t.Error("truncated ciphertext must fail")
	}
}

func TestNotConfigured(t *testing.T) {
	b, err := New(nil)
	if err != nil || b.Configured() {
		t.Fatal("nil key yields an unconfigured box")
	}
	if _, err := b.Seal([]byte("x"), "p"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("seal: %v", err)
	}
	if _, err := New(make([]byte, 16)); err == nil {
		t.Fatal("short key must be rejected")
	}
	if _, err := ParseMasterKey("dG9vLXNob3J0"); err == nil {
		t.Fatal("short base64 key must be rejected")
	}
}

func TestDeriveKey(t *testing.T) {
	b := newBox(t)
	k1, err := b.DeriveKey("idempotency-fingerprint/v1")
	if err != nil || len(k1) != 32 {
		t.Fatalf("derive: len=%d err=%v", len(k1), err)
	}
	if again, _ := b.DeriveKey("idempotency-fingerprint/v1"); !bytes.Equal(again, k1) {
		t.Fatal("derivation must be deterministic")
	}
	if other, _ := b.DeriveKey("idempotency-fingerprint/v2"); bytes.Equal(other, k1) {
		t.Fatal("different labels must yield different keys")
	}
	if other, _ := newBox(t).DeriveKey("idempotency-fingerprint/v1"); bytes.Equal(other, k1) {
		t.Fatal("different master keys must yield different keys")
	}
	if _, err := b.DeriveKey(""); err == nil {
		t.Fatal("empty label must be rejected")
	}
	unconfigured, _ := New(nil)
	if _, err := unconfigured.DeriveKey("x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("unconfigured derive: %v", err)
	}
}

func TestLast4(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "ascii", in: "abcdefgh1234", want: "1234"},
		{name: "unicode", in: "abcdefgh你好", want: "gh你好"},
		{name: "short ascii", in: "short", want: ""},
		{name: "short unicode", in: "😀😀", want: ""},
		{name: "four unicode characters", in: "密钥密钥", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Last4(tt.in); got != tt.want {
				t.Fatalf("Last4(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
