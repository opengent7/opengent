//go:build !linux

package runtimeagent

import "net"

func verifyInitSocketPeer(net.Conn) error { return nil }
