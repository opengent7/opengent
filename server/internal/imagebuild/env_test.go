package imagebuild

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestEnvProxyMatchesConfig(t *testing.T) {
	t.Setenv(EnvProxy, "proxy.internal:3128")
	if got := config.LoadBuildStepEnv().Proxy; got != "proxy.internal:3128" {
		t.Fatalf("config.LoadBuildStepEnv().Proxy = %q, want the value of %s", got, EnvProxy)
	}
}
