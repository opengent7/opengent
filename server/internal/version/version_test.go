package version

import "testing"

func TestImage(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "dev"
	if got := Image("egress"); got != ImageRepository+":egress-latest" {
		t.Fatalf("dev image: %s", got)
	}
	Version = "v0.2.0"
	if got := Image("egress"); got != ImageRepository+":egress-v0.2.0" {
		t.Fatalf("release image: %s", got)
	}
}
