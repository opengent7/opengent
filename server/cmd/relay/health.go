package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// runHealth 请求本机指标端口的 /healthz，供容器健康检查使用（distroless 镜像中没有 shell 与 curl）。
// 只有至少一条连接器会话时返回 nil；addr 是 listen.metrics 在本机可访问的地址。
func runHealth(ctx context.Context, addr string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz %d: %s", resp.StatusCode, body)
	}
	return nil
}
