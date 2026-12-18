package opengent

import (
	"net/http"
	"strings"
)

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
