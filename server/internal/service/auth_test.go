package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestRefreshWithoutTokenDoesNotOpenAuditTransaction(t *testing.T) {
	_, err := (&AuthService{}).Refresh(context.Background(), "")
	if errs.From(err).Code != errs.CodeUnauthenticated {
		t.Fatalf("Refresh() error = %v, want UNAUTHENTICATED", err)
	}
}

func TestRandomPasswordFromUsesUnbiasedSampling(t *testing.T) {
	// alphabet 长度为 56，0xff 会在 crypto/rand.Int 清除高两位后得到 63，必须被拒绝；
	// 随后的 0..23 应逐个映射到字符集前 24 个字符。
	entropy := append([]byte{0xff}, []byte{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11,
		12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23,
	}...)
	got, err := randomPasswordFrom(bytes.NewReader(entropy))
	if err != nil {
		t.Fatal(err)
	}
	const want = "abcdefghijkmnpqrstuvwxyz"
	if got != want || len(got) != 24 {
		t.Fatalf("randomPasswordFrom() = %q (%d), want %q", got, len(got), want)
	}
}

func TestRandomPasswordFromPropagatesEntropyFailure(t *testing.T) {
	want := errors.New("entropy unavailable")
	_, err := randomPasswordFrom(iotest.ErrReader(want))
	if !errors.Is(err, want) || !strings.Contains(err.Error(), "generate password") {
		t.Fatalf("randomPasswordFrom() error = %v", err)
	}
}
