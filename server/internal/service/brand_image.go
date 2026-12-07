package service

import (
	"net/http"

	"github.com/opengent7/opengent/server/internal/domain"
)

// 仅允许 PNG/JPEG/WebP 且嗅探须与声明一致；拒绝 SVG 防公开素材 XSS。
func validateBrandImage(contentType string, data []byte) error {
	if len(data) > domain.MaxBrandImageBytes {
		return domain.ErrBrandImageTooLarge
	}
	switch contentType {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return domain.ErrInvalidBrandImage
	}
	if len(data) == 0 || http.DetectContentType(data) != contentType {
		return domain.ErrInvalidBrandImage
	}
	return nil
}
