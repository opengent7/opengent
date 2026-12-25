package version

import "testing"

func TestChartVersion(t *testing.T) {
	for in, want := range map[string]string{"dev": "", "": "", "v0.2.0": "0.2.0", "v1.0.0-rc.1": "1.0.0-rc.1", "6a807ed": "0.0.0-g6a807ed", "0123456": "0.0.0-g0123456"} {
		if got := ChartVersion(in); got != want {
			t.Errorf("ChartVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
