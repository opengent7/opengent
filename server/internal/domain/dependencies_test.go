package domain

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// 连传递依赖一起检查，避免纯规则依赖的包后来引入 HTTP 或数据库实现。
func TestDomainDependencies(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, "go", "list", "-deps", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("list domain dependencies: %v\n%s", err, output)
	}
	for dependency := range strings.FieldsSeq(string(output)) {
		switch {
		case dependency == "github.com/opengent7/opengent/server/internal/egress":
			t.Errorf("domain must not depend on %s (pulls net/http); import internal/egress/policy instead", dependency)
		case dependency == "net/http",
			dependency == "github.com/gin-gonic/gin",
			strings.HasPrefix(dependency, "github.com/gin-gonic/gin/"),
			strings.HasPrefix(dependency, "github.com/jackc/pgx"):
			t.Errorf("domain must not depend on %s (domain must remain pure Go)", dependency)
		}
	}
}
