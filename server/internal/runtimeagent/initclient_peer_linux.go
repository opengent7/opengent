//go:build linux

package runtimeagent

import (
	"fmt"
	"net"
	"os"

	"github.com/opengent7/opengent/server/internal/oginit"
)

const runtimeAgentUID = 10002

// 校验 init.sock 对端身份：生产容器内（og-runtime UID 10002）仅接受 root（UID 0）监听者，防止 agent 进程占坑窃取凭据。
func verifyInitSocketPeer(conn net.Conn) error {
	uid, err := oginit.UnixPeerUID(conn)
	if err != nil {
		return fmt.Errorf("verify og-init peer credentials: %w", err)
	}
	euid := os.Geteuid()
	if uid == 0 {
		return nil
	}
	if euid == runtimeAgentUID || int(uid) != euid {
		return fmt.Errorf("unexpected og-init peer uid %d", uid)
	}
	return nil
}
