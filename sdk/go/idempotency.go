package opengent

import (
	"net/http"
	"strings"
)

// supportsIdempotency 只对契约声明了 Idempotency-Key 的操作附加幂等键（生成的 operationTable.Idempotent）：
// 公开写操作与返回一次性凭据的操作不声明，服务端不缓存也不重放它们。未知路径不附加，避免给出服务端并不提供的保证。
func (c *Client) supportsIdempotency(req *http.Request) bool {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		return false
	}
	prefix := strings.TrimSuffix(c.refreshPath, "/auth/refresh")
	path, ok := strings.CutPrefix(req.URL.Path, prefix+"/")
	if !ok {
		return false
	}
	for _, op := range operationTable {
		if op.Method == req.Method && matchesOperationPath("/"+path, op.Path) {
			return op.Idempotent
		}
	}
	return false
}

func matchesOperationPath(path, template string) bool {
	parts, pattern := strings.Split(path, "/"), strings.Split(template, "/")
	if len(parts) != len(pattern) {
		return false
	}
	for i, segment := range pattern {
		start := strings.IndexByte(segment, '{')
		if start < 0 {
			if parts[i] != segment {
				return false
			}
			continue
		}
		end := strings.IndexByte(segment, '}')
		if end <= start || !strings.HasPrefix(parts[i], segment[:start]) ||
			!strings.HasSuffix(parts[i], segment[end+1:]) || len(parts[i]) <= start+len(segment)-end-1 {
			return false
		}
	}
	return true
}
