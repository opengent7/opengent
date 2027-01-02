package runtimeagent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

const ControlPort = 7444

const ForwardPort = 7443

var ErrStaleConfiguration = errors.New("stale runtime configuration")

var ErrStaleCapabilities = errors.New("stale runtime capabilities")

var ErrStaleRunOp = errors.New("stale runtime run operation")

type Client struct {
	Dial                 func(ctx context.Context) (net.Conn, error)
	Cert                 tls.Certificate
	GetClientCertificate func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	ReuseConnections     bool

	drainTimeout time.Duration

	once   sync.Once
	tr     atomic.Pointer[http.Transport]
	client *http.Client
	closed atomic.Bool
}

func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	if tr := c.tr.Load(); tr != nil {
		tr.CloseIdleConnections()
	}
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	c.closed.Store(true)
	c.CloseIdleConnections()
}

type Pairing struct {
	ID         string   `json:"id"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expires_at"`
}

type StatusError struct {
	Method, Path string
	Code         int
	Body         string
}

func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("%s %s: status %d", e.Method, e.Path, e.Code)
	}
	return fmt.Sprintf("%s %s: status %d: %s", e.Method, e.Path, e.Code, e.Body)
}

// external: D-020 authenticates the instance through the tunnel. Bind subsequent
// connections to the key that completed the first TLS handshake for this client.
type runtimePeer struct {
	first atomic.Pointer[x509.Certificate]
}

func (p *runtimePeer) checkKey(leaf *x509.Certificate) error {
	if first := p.first.Load(); first != nil && !bytes.Equal(first.RawSubjectPublicKeyInfo, leaf.RawSubjectPublicKeyInfo) {
		return errors.New("runtime server key changed")
	}
	return nil
}

func (p *runtimePeer) trustAnchor(chain []*x509.Certificate) (*x509.Certificate, error) {
	if len(chain) != 1 {
		return nil, errors.New("expected a single runtime certificate")
	}
	leaf := chain[0]
	if !bytes.Equal(leaf.RawIssuer, leaf.RawSubject) || !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth) {
		return nil, errors.New("invalid runtime server certificate")
	}
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil {
		return nil, fmt.Errorf("verify runtime self-signature: %w", err)
	}
	return leaf, p.checkKey(leaf)
}

func (c *Client) http() *http.Client {
	c.once.Do(func() {
		var peer runtimePeer
		tr := &http.Transport{
			DisableKeepAlives:   !c.ReuseConnections,
			MaxIdleConns:        8,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				raw, err := c.Dial(ctx)
				if err != nil {
					return nil, err
				}
				tlsCfg := pki.PinnedClientTLSConfig("", peer.trustAnchor)
				if c.GetClientCertificate != nil {
					tlsCfg.GetClientCertificate = c.GetClientCertificate
				} else {
					tlsCfg.Certificates = []tls.Certificate{c.Cert}
				}
				tc := tls.Client(raw, tlsCfg)
				if err := tc.HandshakeContext(ctx); err != nil {
					_ = raw.Close()
					return nil, err
				}
				leaf := tc.ConnectionState().PeerCertificates[0]
				if !peer.first.CompareAndSwap(nil, leaf) {
					if err := peer.checkKey(leaf); err != nil {
						_ = raw.Close()
						return nil, err
					}
				}
				return tc, nil
			},
		}
		c.tr.Store(tr)
		c.client = &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		if c.closed.Load() {
			tr.CloseIdleConnections()
		}
	})
	return c.client
}

const (
	maxResponseDrainBytes   = 4096
	defaultResponseDrainTTL = 250 * time.Millisecond
)

func (c *Client) responseDrainTimeout() time.Duration {
	if c.drainTimeout > 0 {
		return c.drainTimeout
	}
	return defaultResponseDrainTTL
}

func (c *Client) drainAndCloseResponse(resp *http.Response, drain bool, cancel context.CancelFunc) {
	if drain && c.ReuseConnections && !c.closed.Load() && !resp.Close && resp.ContentLength != 0 {
		timer := time.AfterFunc(c.responseDrainTimeout(), cancel)
		_, _ = io.CopyN(io.Discard, resp.Body, maxResponseDrainBytes)
		timer.Stop()
	}
	_ = resp.Body.Close()
	if c.closed.Load() {
		c.CloseIdleConnections()
	}
}

func (c *Client) do(ctx context.Context, method, path string, body, out any, want int) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	reqCtx := ctx
	var reqCancel context.CancelFunc
	if c.ReuseConnections {
		reqCtx, reqCancel = context.WithCancel(ctx)
		defer reqCancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, method, "https://runtime-agent"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.closed.Load() {
		req.Close = true
	}
	resp, err := c.http().Do(req)
	if err != nil {
		if c.closed.Load() || (ctx.Err() == nil && c.ReuseConnections) {
			c.CloseIdleConnections()
		}
		return err
	}
	drain := true
	defer func() {
		c.drainAndCloseResponse(resp, drain, reqCancel)
	}()
	if path == "/v1/config" && resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode != want {
		switch path {
		case "/v1/pairing", "/v1/pairing:abort", "/v1/sessions:revoke":
			return &StatusError{Method: method, Path: path, Code: resp.StatusCode}
		}
		limit := int64(512)
		if _, ok := out.(*SyncResult); ok {
			limit = 1 << 20
		}
		msg, rerr := io.ReadAll(io.LimitReader(resp.Body, limit))
		if rerr != nil {
			drain = false
		}
		if result, ok := out.(*SyncResult); ok {
			var partial SyncResult
			if json.Unmarshal(msg, &partial) == nil {
				*result = partial
			}
		}
		if len(msg) > 512 {
			msg = msg[:512]
		}
		if path == "/v1/config" && resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: %s", ErrStaleConfiguration, bytes.TrimSpace(msg))
		}
		if path == "/v1/capabilities" && resp.StatusCode == http.StatusConflict && bytes.Contains(msg, []byte("stale")) {
			return fmt.Errorf("%w: %s", ErrStaleCapabilities, bytes.TrimSpace(msg))
		}
		if strings.HasPrefix(path, "/v1/drain") && resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: %s", ErrStaleRunOp, bytes.TrimSpace(msg))
		}
		return &StatusError{Method: method, Path: path, Code: resp.StatusCode, Body: string(bytes.TrimSpace(msg))}
	}
	if out != nil {
		const maxReply = 1 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
		drain = false
		if err != nil {
			return err
		}
		if len(data) > maxReply {
			return errors.New("runtime agent response too large")
		}
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *Client) PutConfigWithResult(ctx context.Context, cfg ConfigRequest) (SyncResult, error) {
	if cfg.Env == nil {
		cfg.Env = map[string]string{}
	}
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/config", cfg, &out, http.StatusOK)
	return out, err
}

func (c *Client) PutCapabilities(ctx context.Context, caps Capabilities) (SyncResult, error) {
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/capabilities", caps, &out, http.StatusOK)
	return out, err
}

var ErrModelsNotSupported = errors.New("the runtime agent cannot update models while running")

func (c *Client) PutModels(ctx context.Context, models ModelsRequest) (SyncResult, error) {
	if models.ModelProviders == nil {
		models.ModelProviders = []adapter.ModelProvider{}
	}
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/models", models, &out, http.StatusOK)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed) {
		return out, ErrModelsNotSupported
	}
	return out, err
}

func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var out StatusResponse
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, &out, http.StatusOK)
	return out, err
}

func (c *Client) IssuePairing(ctx context.Context) (Pairing, error) {
	return c.issuePairing(ctx, nil)
}

func (c *Client) IssueBreakGlassPairing(ctx context.Context, scopes []string, label string) (Pairing, error) {
	if err := oginit.ValidBreakGlassPairing(scopes, label); err != nil {
		return Pairing{}, err
	}
	return c.issuePairing(ctx, pairingRequest{Scopes: scopes, Label: label})
}

func (c *Client) issuePairing(ctx context.Context, body any) (Pairing, error) {
	var out oginit.Pairing
	if err := c.do(ctx, http.MethodPost, "/v1/pairing", body, &out, http.StatusOK); err != nil {
		return Pairing{}, err
	}
	return Pairing(out), nil
}

func (c *Client) AbortPairing(ctx context.Context, pairingID string) error {
	if !oginit.ValidPairingID(pairingID) {
		return errors.New("invalid pairing id")
	}
	var out json.RawMessage
	err := c.do(ctx, http.MethodPost, "/v1/pairing:abort", map[string]string{"id": pairingID}, &out, http.StatusOK)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed || se.Code == http.StatusNotImplemented) {
			return ErrAbortPairingUnsupported
		}
		return err
	}
	if !oginit.ValidAbortReceipt(out) {
		return errors.New("runtime agent did not acknowledge abort_pairing")
	}
	return nil
}

func (c *Client) RevokeLabeledSessions(ctx context.Context, label string) (int, error) {
	if !oginit.ValidGrantLabel(label) {
		return 0, errors.New("invalid session label")
	}
	var out revocationReceipt
	err := c.do(ctx, http.MethodPost, "/v1/sessions:revoke", map[string]string{"label": label}, &out, http.StatusOK)
	return out.count, err
}

func (c *Client) RevokeSessions(ctx context.Context) (int, error) {
	var out revocationReceipt
	err := c.do(ctx, http.MethodPost, "/v1/sessions:revoke", nil, &out, http.StatusOK)
	return out.count, err
}

func (c *Client) Activity(ctx context.Context) (Activity, error) {
	var out Activity
	err := c.do(ctx, http.MethodGet, "/v1/activity", nil, &out, http.StatusOK)
	return out, err
}

func (c *Client) Drain(ctx context.Context) (DrainResult, error) {
	return c.DrainFor(ctx, "", "")
}

var ErrDrainIfIdleUnsupported = errors.New("runtime agent does not support conditional idle drain")

func (c *Client) DrainFor(ctx context.Context, holder, runOpID string) (DrainResult, error) {
	path := drainQueryPath("/v1/drain", holder, runOpID)
	var out DrainResult
	err := c.do(ctx, http.MethodPost, path, nil, &out, http.StatusOK)
	return out, err
}

func (c *Client) DrainIfIdleFor(ctx context.Context, holder, runOpID string) (DrainIfIdleResult, error) {
	path := drainQueryPath("/v1/drain-if-idle", holder, runOpID)
	var out DrainIfIdleResult
	err := c.do(ctx, http.MethodPost, path, nil, &out, http.StatusOK)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed || se.Code == http.StatusNotImplemented) {
		return DrainIfIdleResult{}, ErrDrainIfIdleUnsupported
	}
	return out, err
}

func (c *Client) Undrain(ctx context.Context) error {
	return c.UndrainFor(ctx, "", "")
}

func (c *Client) UndrainFor(ctx context.Context, holder, runOpID string) error {
	return c.do(ctx, http.MethodDelete, drainQueryPath("/v1/drain", holder, runOpID), nil, nil, http.StatusNoContent)
}

func drainQueryPath(base, holder, runOpID string) string {
	q := url.Values{}
	if holder != "" {
		q.Set("holder", holder)
	}
	if runOpID != "" {
		q.Set("run_op_id", runOpID)
	}
	if encoded := q.Encode(); encoded != "" {
		return base + "?" + encoded
	}
	return base
}

var ErrNoJob = errors.New("runtime agent has no such job")

func (c *Client) StartSnapshot(ctx context.Context, req SnapshotRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/snapshot", req, nil, http.StatusAccepted)
}

func (c *Client) SnapshotStatus(ctx context.Context) (JobStatus, error) {
	return c.jobStatus(ctx, "/v1/snapshot")
}

func (c *Client) StartRestore(ctx context.Context, req RestoreRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/restore", req, nil, http.StatusAccepted)
}

func (c *Client) RestoreStatus(ctx context.Context) (JobStatus, error) {
	return c.jobStatus(ctx, "/v1/restore")
}

func (c *Client) jobStatus(ctx context.Context, path string) (JobStatus, error) {
	var out JobStatus
	err := c.do(ctx, http.MethodGet, path, nil, &out, http.StatusOK)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return out, ErrNoJob
	}
	return out, err
}

type Check = oginit.Check

type LogTail = oginit.LogTail

type ConfigureTimings = oginit.ConfigureTimings

func (c *Client) Logs(ctx context.Context, tail int) (LogTail, error) {
	var out LogTail
	path := "/v1/logs"
	if tail > 0 {
		path += "?tail=" + strconv.Itoa(tail)
	}
	err := c.do(ctx, http.MethodGet, path, nil, &out, http.StatusOK)
	return out, err
}

func (c *Client) SelfCheck(ctx context.Context) ([]Check, error) {
	var out []Check
	err := c.do(ctx, http.MethodGet, "/v1/selfcheck", nil, &out, http.StatusOK)
	return out, err
}

const EnvironmentDescriptorPath = "/.well-known/t3/environment"

type DescriptorError struct {
	Category string
	Status   int
	err      error
}

func (e *DescriptorError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("GET %s: %s (status %d)", EnvironmentDescriptorPath, e.Category, e.Status)
	}
	return fmt.Sprintf("GET %s: %s", EnvironmentDescriptorPath, e.Category)
}

func (e *DescriptorError) Unwrap() error { return e.err }

func (c *Client) EnvironmentID(ctx context.Context) (string, error) {
	reqCtx := ctx
	var reqCancel context.CancelFunc
	if c.ReuseConnections {
		reqCtx, reqCancel = context.WithCancel(ctx)
		defer reqCancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://runtime-agent"+EnvironmentDescriptorPath, nil)
	if err != nil {
		return "", err
	}
	if c.closed.Load() {
		req.Close = true
	}
	resp, err := c.http().Do(req)
	if err != nil {
		if c.closed.Load() || (ctx.Err() == nil && c.ReuseConnections) {
			c.CloseIdleConnections()
		}
		return "", &DescriptorError{Category: "transport", err: err}
	}
	drain := true
	defer func() {
		c.drainAndCloseResponse(resp, drain, reqCancel)
	}()
	if resp.StatusCode != http.StatusOK {
		return "", &DescriptorError{Category: "status", Status: resp.StatusCode}
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	drain = false
	if err != nil {
		return "", &DescriptorError{Category: "transport", Status: resp.StatusCode, err: err}
	}
	invalid := &DescriptorError{Category: "invalid_descriptor", Status: resp.StatusCode}
	if len(body) > limit {
		return "", invalid
	}
	var out struct {
		EnvironmentID string `json:"environmentId"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&out); err != nil || out.EnvironmentID == "" {
		return "", invalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", invalid
	}
	return out.EnvironmentID, nil
}
