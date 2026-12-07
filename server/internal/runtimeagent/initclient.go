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

type InitClient interface {
	Do(ctx context.Context, req oginit.Request) (*oginit.Response, error)
}

type SocketInit struct {
	Path string
}

func (s *SocketInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.Path)
	if err != nil {
		return nil, fmt.Errorf("connect og-init: %w", err)
	}
	if err := verifyInitSocketPeer(conn); err != nil {
		_ = conn.Close()
		return nil, err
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

// 关闭连接时撤销 AfterFunc 回调，防长生命周期父 ctx 泄漏。
type contextConn struct {
	net.Conn
	stop func() bool
}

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
