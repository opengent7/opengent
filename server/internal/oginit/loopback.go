package oginit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
)

func NewT3LoopbackClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:     dialT3Loopback,
			IdleConnTimeout: 30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func dialT3Loopback(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(host, "localhost") {
		address = net.JoinHostPort("127.0.0.1", port)
	} else if !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("T3 control endpoint must be on loopback")
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, address)
}
