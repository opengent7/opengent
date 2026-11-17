package imagebuild

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
)

// Operator 以 EnvProxy 注入代理地址，受信步骤经 config.LoadBuildStepEnv 读取：两边必须是同一个变量。
func TestEnvProxyMatchesConfig(t *testing.T) {
	t.Setenv(EnvProxy, "proxy.internal:3128")
	if got := config.LoadBuildStepEnv().Proxy; got != "proxy.internal:3128" {
		t.Fatalf("config.LoadBuildStepEnv().Proxy = %q, want the value of %s", got, EnvProxy)
	}
}
