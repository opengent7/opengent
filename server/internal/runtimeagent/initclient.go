package runtimeagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// InitClient 调用 og-init（经 /run/opengent/init.sock）。
type InitClient interface {
	Do(ctx context.Context, req oginit.Request) (*oginit.Response, error)
}

// SocketInit 是基于 Unix 套接字的 InitClient。
type SocketInit struct {
	Path string
}

// Do 发送一个请求并读取响应（每个请求一条连接）。
func (s *SocketInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.Path)
	if err != nil {
		return nil, fmt.Errorf("connect og-init: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return nil, fmt.Errorf("read og-init response: %w", err)
	}
	var resp oginit.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("decode og-init response: %w", err)
	}
	if !resp.OK {
		return &resp, errors.New("og-init: " + resp.Error)
	}
	return &resp, nil
}
