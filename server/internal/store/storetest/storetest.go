//go:build integration

package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const defaultPostgresImage = "postgres:18-alpine"

// 可用 OPENGENT_TEST_PG_IMAGE 覆盖（如回归 PG 15/16）。
func PostgresImage() string {
	if v := strings.TrimSpace(os.Getenv("OPENGENT_TEST_PG_IMAGE")); v != "" {
		return v
	}
	return defaultPostgresImage
}

// 返回超级用户连接串供迁移；应用查询须经 store.Open 切换 opengent_app 才触发 RLS。
// 若显式设置 OPENGENT_TEST_DATABASE_URL（例如无本地 Docker 守护进程的纯 K8s 节点执行编译好的集成测试），直接复用该库。
func StartPostgres(ctx context.Context) (url string, terminate func(), err error) {
	if ext := strings.TrimSpace(os.Getenv("OPENGENT_TEST_DATABASE_URL")); ext != "" {
		return ext, func() {}, nil
	}
	ctr, err := postgres.Run(ctx, PostgresImage(),
		postgres.WithDatabase("opengent"), postgres.WithUsername("opengent"), postgres.WithPassword("opengent"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		return "", nil, fmt.Errorf("start postgres: %w", err)
	}
	terminate = func() { _ = testcontainers.TerminateContainer(ctr) }
	url, err = ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		terminate()
		return "", nil, err
	}
	return url, terminate, nil
}
