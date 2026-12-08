package e2bwire

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type RouteMode int

const (
	// RouteHeader 通过 E2b-Sandbox-Id / E2b-Sandbox-Port 请求头路由（标准 E2B 云与 E2B Embed）。
	RouteHeader RouteMode = iota
	// RouteHost 直接按 Host: 49983-<sandboxID>.<domain> 路由（CubeProxy 与 Perplexity SPACE 数据面）。
	RouteHost
)

func (c *Client) EnvdURL(t sandbox.Target, sess Session) (string, error) {
	if t.SandboxURL != "" {
		return strings.TrimRight(t.SandboxURL, "/"), nil
	}
	domain := ""
	if sess.Domain != nil {
		domain = *sess.Domain
	}
	if domain == "" {
		u, err := url.Parse(t.Endpoint)
		if err != nil {
			return "", err
		}
		domain = strings.TrimPrefix(u.Hostname(), "api.")
	}
	if slices.Contains(c.SupportedDomains, domain) {
		return "https://sandbox." + domain, nil
	}
	return "https://" + strconv.Itoa(EnvdPort) + "-" + sess.SandboxID + "." + domain, nil
}

func (c *Client) RunScript(ctx context.Context, t sandbox.Target, sess Session, script string, env map[string]string, args []string, route RouteMode) error {
	base, err := c.EnvdURL(t, sess)
	if err != nil {
		return err
	}
	args = append([]string{"-c", script, "og-start"}, args...)
	msg, err := json.Marshal(map[string]any{
		"process": map[string]any{"cmd": "/bin/sh", "args": args, "envs": maps.Clone(env), "cwd": "/"},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	host := ""
	if route == RouteHost && sess.Domain != nil && *sess.Domain != "" {
		host = strconv.Itoa(EnvdPort) + "-" + sess.SandboxID + "." + *sess.Domain
	}
	return c.startProcess(ctx, t, base, host, sess, msg)
}

func (c *Client) startProcess(ctx context.Context, t sandbox.Target, base, host string, sess Session, msg []byte) error {
	var body bytes.Buffer
	body.WriteByte(0)
	_ = binary.Write(&body, binary.BigEndian, uint32(len(msg))) //nolint:gosec // 请求只有几 KB
	body.Write(msg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/process.Process/Start", &body)
	if err != nil {
		return err
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("E2b-Sandbox-Id", sess.SandboxID)
	req.Header.Set("E2b-Sandbox-Port", strconv.Itoa(EnvdPort))
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("root:")))
	if sess.EnvdAccessToken != "" {
		req.Header.Set("X-Access-Token", sess.EnvdAccessToken)
	}
	resp, err := c.ClientFor(t).Do(req)
	if err != nil {
		return fmt.Errorf("%s: start og-init: %w", c.prefix(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("%s: start og-init: HTTP %d %s", c.prefix(), resp.StatusCode, sandbox.Redact(strings.TrimSpace(string(raw)), sess.EnvdAccessToken))
	}
	return sandbox.RedactError(readStartStream(c.prefix(), resp.Body), sess.EnvdAccessToken)
}

func readStartStream(prefix string, r io.Reader) error {
	for {
		var head [5]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return fmt.Errorf("%s: start og-init: the stream ended before the process exited: %w", prefix, err)
		}
		n := binary.BigEndian.Uint32(head[1:])
		if n > 1<<20 {
			return errors.New(prefix + ": start og-init: oversized stream message")
		}
		raw := make([]byte, n)
		if _, err := io.ReadFull(r, raw); err != nil {
			return fmt.Errorf("%s: start og-init: %w", prefix, err)
		}
		if head[0]&0x02 != 0 { // 流结束消息：成功时没有 error
			var end struct {
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal(raw, &end)
			if end.Error != nil {
				return fmt.Errorf("%s: start og-init: %s %s", prefix, end.Error.Code, end.Error.Message)
			}
			return errors.New(prefix + ": start og-init: the stream ended before the process exited")
		}
		var ev struct {
			Event struct {
				End *struct {
					ExitCode int    `json:"exitCode"`
					Status   string `json:"status"`
					Error    string `json:"error"`
				} `json:"end"`
			} `json:"event"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("%s: start og-init: %w", prefix, err)
		}
		if e := ev.Event.End; e != nil {
			if e.ExitCode != 0 || e.Error != "" {
				return fmt.Errorf("%s: start og-init: %s %s", prefix, e.Status, e.Error)
			}
			return nil
		}
	}
}
