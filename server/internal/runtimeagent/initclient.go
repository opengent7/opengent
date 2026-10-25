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
	conn = closeOnCancel(ctx, conn)
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, fmt.Errorf("write og-init request: %w", err)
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

// contextConn 在连接关闭时撤销取消回调，避免已完成请求一直挂在父 context 上。
type contextConn struct {
	net.Conn
	stop func() bool
}

// Close 释放连接与取消回调；重复关闭遵循底层连接的语义。
func (c *contextConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

func closeOnCancel(ctx context.Context, conn net.Conn) net.Conn {
	return &contextConn{
		Conn: conn,
		stop: context.AfterFunc(ctx, func() { _ = conn.Close() }),
	}
}
