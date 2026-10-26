package service

import (
	"net/http"

	"github.com/opengent7/opengent/server/internal/domain"
)

// validateBrandImage 校验品牌图片：大小不超过上限，实际内容与声明的类型一致且只允许 PNG、JPEG、WebP。
// 不接受 SVG：素材公开读取，SVG 可以携带脚本。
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
