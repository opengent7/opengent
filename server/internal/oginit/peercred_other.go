//go:build !linux

package oginit

import (
	"errors"
	"net"
)

// UnixPeerUID 只在 Linux 上可用；og-init 只运行在 Linux 容器中。
func UnixPeerUID(net.Conn) (uint32, error) {
	return 0, errors.New("peer credentials are only supported on linux")
}
