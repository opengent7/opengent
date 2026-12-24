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
	RouteHeader RouteMode = iota
	RouteHost
)

func (c *Client) EnvdURL(t sandbox.Target, sess Session) (string, error) {
	if t.SandboxURL != "" {
		return strings.TrimRight(t.SandboxURL, "/"), nil
	}
	domain := ""
	if sess.Domain != nil {
		domain = strings.TrimSpace(*sess.Domain)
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

func (c *Client) RunScript(ctx context.Context, t sandbox.Target, sess Session, script string, env map[string]string, args []string) error {
	base, err := c.EnvdURL(t, sess)
	if err != nil {
		return err
	}
	args = append([]string{"-c", script, "og-start"}, args...)
	cleanEnv := maps.Clone(env)
	if cleanEnv == nil {
		cleanEnv = map[string]string{}
	}
	delete(cleanEnv, sandbox.TokenEnv)
	if script != DeliverBootstrapTokenScript {
		delete(cleanEnv, TokenDeliveryEnv)
	}
	cleanEnv["OPENGENT_TUNNEL_TOKEN_DELIVERY"] = "file"
	cleanEnv["OPENGENT_IDENTITY_DIR"] = "/var/lib/opengent-runtime/identity"
	cleanEnv["OPENGENT_AGENT_UID"], cleanEnv["OPENGENT_AGENT_GID"] = "10001", "10001"
	cleanEnv["OPENGENT_RUNTIME_UID"], cleanEnv["OPENGENT_RUNTIME_GID"] = "10002", "10002"
	msg, err := json.Marshal(map[string]any{
		"process": map[string]any{"cmd": "/bin/sh", "args": args, "envs": cleanEnv, "cwd": "/"},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	host := ""
	if c.EnvdRoute == RouteHost && t.SandboxURL != "" {
		domain := ""
		if sess.Domain != nil {
			domain = strings.TrimSpace(*sess.Domain)
		}
		if domain == "" {
			return fmt.Errorf("%s: missing sandbox domain for envd host routing", c.prefix())
		}
		host = strconv.Itoa(EnvdPort) + "-" + sess.SandboxID + "." + domain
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
		if head[0]&0x02 != 0 {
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
