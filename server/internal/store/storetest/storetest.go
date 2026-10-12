//go:build integration

// Package storetest 为集成测试启动临时 PostgreSQL（testcontainers）。
package storetest

import (
	"context"
	"fmt"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// StartPostgres 启动 PostgreSQL 容器，返回超级用户连接串与清理函数。
// 迁移以该连接执行；应用查询须通过 store.Open 切换到 opengent_app，RLS 才会生效。
func StartPostgres(ctx context.Context) (url string, terminate func(), err error) {
	ctr, err := postgres.Run(ctx, "postgres:16-alpine",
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
