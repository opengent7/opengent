// Package pagination 实现游标分页的 page_token 编解码（需求文档 §15.1）。
//
// page_token 对客户端是不透明字符串；内部是上一页最后一条记录的排序键。
package pagination

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
)

const (
	// DefaultPageSize 是未指定 page_size 时的默认值。
	DefaultPageSize = 50
	// MaxPageSize 是 page_size 的上限。
	MaxPageSize = 200
)

// Cursor 是分页游标：上一页最后一条记录的创建时间与 ID（按 created_at, id 排序）。
type Cursor struct {
	CreatedAt string `json:"c"`
	ID        string `json:"i"`
}

// PageSize 规范化客户端传入的 page_size。
func PageSize(requested int) int {
	switch {
	case requested <= 0:
		return DefaultPageSize
	case requested > MaxPageSize:
		return MaxPageSize
	default:
		return requested
	}
}

// Encode 把游标编码为 page_token。
func Encode(c Cursor) string {
	b, _ := json.Marshal(c) // Cursor 只含字符串字段，不会失败
	return base64.RawURLEncoding.EncodeToString(b)
}

// Decode 解析 page_token；空字符串表示第一页。
func Decode(token string) (*Cursor, error) {
	if token == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("decode page token: %w", err)
	}
	var c Cursor
	if err := json.Unmarshal(b, &c); err != nil || c.ID == "" {
		return nil, fmt.Errorf("invalid page token")
	}
	return &c, nil
}
