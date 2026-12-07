package actionpath

import "testing"

func TestToInternal(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/api/v1/instances/ins_01:start", "/api/v1/instances/ins_01/_actions/start"},
		{"/api/v1/instances/ins_01:keep-awake", "/api/v1/instances/ins_01/_actions/keep-awake"},
		{"/api/v1/lifecycle-policies:effective", "/api/v1/lifecycle-policies/_actions/effective"},
		{"/instances/{id}:rebuild", "/instances/{id}/_actions/rebuild"},
		{"/api/v1/instances/ins_01", "/api/v1/instances/ins_01"},
		{"/api/v1/instances", "/api/v1/instances"},
		{"/api/v1/files/a:B", "/api/v1/files/a:B"}, // 操作名必须小写
		{"/api/v1/:start", "/api/v1/:start"},       // 冒号前必须有资源
		{"/api/v1/x:1start", "/api/v1/x:1start"},   // 操作名必须以字母开头
		{"/", "/"},
	}
	for _, c := range cases {
		if got := ToInternal(c.in); got != c.want {
			t.Errorf("ToInternal(%q) = %q, want %q", c.in, got, c.want)
		}
		if c.in != c.want {
			if back := ToExternal(c.want); back != c.in {
				t.Errorf("ToExternal(%q) = %q, want %q", c.want, back, c.in)
			}
		}
	}
	for _, unchanged := range []string{"/", "/api/v1/instances", "/_actions/start", "/api/v1/instances/_actions/Bad", "/api/v1/instances/_actions/start/extra"} {
		if got := ToExternal(unchanged); got != unchanged {
			t.Errorf("ToExternal(%q) = %q, want unchanged", unchanged, got)
		}
	}
}
