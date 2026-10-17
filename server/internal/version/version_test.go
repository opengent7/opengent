package version

import "testing"

func TestImage(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "dev"
	if got := Image("egress"); got != ImageNamespace+"/egress:latest" {
		t.Fatalf("dev image: %s", got)
	}
	Version = "v0.2.0"
	if got := Image("egress"); got != ImageNamespace+"/egress:v0.2.0" {
		t.Fatalf("release image: %s", got)
	}
}

func TestChartVersion(t *testing.T) {
	for in, want := range map[string]string{"dev": "", "": "", "v0.2.0": "0.2.0", "v1.0.0-rc.1": "1.0.0-rc.1", "6a807ed": "0.0.0-g6a807ed", "0123456": "0.0.0-g0123456"} {
		if got := ChartVersion(in); got != want {
			t.Errorf("ChartVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
