package envid

import "testing"

// 测试向量由独立实现生成（Python uuid.uuid5，命名空间 3b0e6c8a-4f2d-4c1e-9a57-0d6e2b8f1c43）。
func TestForInstanceVectors(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ins_01j9z3k6x8q2w5e7r9t1y3u5i7", "ea59a095-3a71-56f1-bba3-3f5fb120672c"},
		{"ins_x", "0d991fda-f0fb-5d3a-a190-e9b6333b1806"},
		{"", "b178cdd7-bcb5-5b3c-aa5e-3b3c612ceeb9"},
	} {
		if got := ForInstance(tc.in); got != tc.want {
			t.Errorf("ForInstance(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}
