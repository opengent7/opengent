//go:build !linux

package oginit

import (
	"errors"
	"net"
)

func UnixPeerCred(net.Conn) (PeerCred, error) {
	return PeerCred{}, errors.New("peer credentials are only supported on linux")
}

func UnixPeerUID(net.Conn) (uint32, error) {
	return 0, errors.New("peer credentials are only supported on linux")
}
