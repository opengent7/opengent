//go:build !linux

package oginit

import (
	"errors"
	"net"
)

func UnixPeerUID(net.Conn) (uint32, error) {
	return 0, errors.New("peer credentials are only supported on linux")
}
