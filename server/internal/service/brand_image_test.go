package service

import (
	"encoding/base64"
	"errors"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestValidateBrandImage(t *testing.T) {
	// 1×1 PNG。
	tinyPNG, err := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGNgYGD4DwABBAEAwS2OUAAAAABJRU5ErkJggg==",
	)
	if err != nil {
		t.Fatal(err)
	}
	atLimit := make([]byte, domain.MaxBrandImageBytes)
	copy(atLimit, tinyPNG)
	overLimit := append(append([]byte{}, atLimit...), 0)
	// 校验保持 MIME 嗅探语义，不额外要求解码整张图片。
	jpegHeader := []byte("\xff\xd8\xff")
	webpHeader := []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")
	for _, tc := range []struct {
		name, ct string
		data     []byte
		want     error
	}{
		{name: "png", ct: "image/png", data: tinyPNG},
		{name: "jpeg header", ct: "image/jpeg", data: jpegHeader},
		{name: "webp header", ct: "image/webp", data: webpHeader},
		{name: "declared jpeg but png", ct: "image/jpeg", data: tinyPNG, want: domain.ErrInvalidBrandImage},
		{name: "declared png but webp", ct: "image/png", data: webpHeader, want: domain.ErrInvalidBrandImage},
		{name: "svg", ct: "image/svg+xml", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), want: domain.ErrInvalidBrandImage},
		{name: "html as png", ct: "image/png", data: []byte("<html><script>alert(1)</script>"), want: domain.ErrInvalidBrandImage},
		{name: "empty", ct: "image/png", want: domain.ErrInvalidBrandImage},
		{name: "missing type", data: tinyPNG, want: domain.ErrInvalidBrandImage},
		{name: "type parameters rejected", ct: "image/png; charset=utf-8", data: tinyPNG, want: domain.ErrInvalidBrandImage},
		{name: "type case preserved", ct: "IMAGE/PNG", data: tinyPNG, want: domain.ErrInvalidBrandImage},
		{name: "below limit", ct: "image/png", data: atLimit[:domain.MaxBrandImageBytes-1]},
		{name: "at limit", ct: "image/png", data: atLimit},
		{name: "over limit", ct: "image/png", data: overLimit, want: domain.ErrBrandImageTooLarge},
		{name: "size before unsupported type", ct: "image/svg+xml", data: overLimit, want: domain.ErrBrandImageTooLarge},
		{name: "size before mismatched type", ct: "image/jpeg", data: overLimit, want: domain.ErrBrandImageTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateBrandImage(tc.ct, tc.data); !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
}
