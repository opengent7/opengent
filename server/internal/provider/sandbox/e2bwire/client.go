package e2bwire

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	APIKeyHeader = "X-API-KEY"
	EnvdPort     = 49983
	MetaInstance = "opengent.instance"
	CallTimeout  = 60 * time.Second
	MissingPolls = 30
)

var ErrSandboxMissing = errors.New("sandbox does not exist and creating an empty replacement is not allowed")

var ErrPauseSupersededRun = errors.New("pause observed on a newer sandbox run generation")

type APIError struct {
	Prefix    string
	Status    int
	Code      int    `json:"code"`
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s: HTTP %d %s", e.Prefix, e.Status, strings.TrimSpace(e.ErrorCode+" "+e.Message))
}

func NotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func Conflict(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusConflict
}

func Unavailable(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusServiceUnavailable
}

type Listed struct {
	SandboxID string    `json:"sandboxID"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"startedAt"`
}

type Session struct {
	SandboxID       string  `json:"sandboxID"`
	EnvdAccessToken string  `json:"envdAccessToken"`
	Domain          *string `json:"domain"`
}

type TemplateBuild struct {
	BuildID   string    `json:"buildID"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	Reason    *struct {
		Message string `json:"message"`
	} `json:"reason"`
}

type Client struct {
	Prefix           string
	HTTP             *http.Client
	SaaSHTTP         *http.Client
	PollInterval     time.Duration
	TTL              time.Duration
	Templates        sandbox.TemplateRecorder
	Resolve          func(ctx context.Context, host string) ([]netip.Addr, error)
	SupportedDomains []string
}

func (c *Client) prefix() string {
	if c.Prefix == "" {
		return "e2b"
	}
	return c.Prefix
}

func (c *Client) ClientFor(t sandbox.Target) *http.Client {
	if t.Hosting == domain.SandboxSaaS && c.SaaSHTTP != nil {
		return c.SaaSHTTP
	}
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) TTLSeconds() int {
	if c.TTL <= 0 {
		return 3600
	}
	return int(c.TTL / time.Second)
}

func (c *Client) Interval() time.Duration {
	if c.PollInterval <= 0 {
		return 2 * time.Second
	}
	return c.PollInterval
}

func (c *Client) Do(ctx context.Context, t sandbox.Target, method, path string, body, out any) error {
	_, err := c.DoHeader(ctx, t, method, path, body, out)
	return err
}

func (c *Client) DoHeader(ctx context.Context, t sandbox.Target, method, path string, body, out any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Endpoint, "/")+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set(APIKeyHeader, t.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.ClientFor(t).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.prefix(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.Header, fmt.Errorf("%s: read response body: %w", c.prefix(), err)
	}
	if resp.StatusCode >= 300 {
		e := &APIError{Prefix: c.prefix(), Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		e.Message, e.ErrorCode = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.ErrorCode, t.APIKey)
		return resp.Header, e
	}
	if out != nil && len(raw) > 0 {
		return resp.Header, json.Unmarshal(raw, out)
	}
	return resp.Header, nil
}

func (c *Client) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	err := c.Do(ctx, t, http.MethodGet, "/v2/sandboxes?limit=1", nil, nil)
	var e *APIError
	switch {
	case err == nil:
		return provider.SandboxCheck{Reachable: true, Authorized: true}
	case errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &e):
		return provider.SandboxCheck{Reachable: true, Error: e.Error()}
	}
	return provider.SandboxCheck{Error: err.Error()}
}

func (c *Client) Find(ctx context.Context, t sandbox.Target, instanceID string) (*Listed, error) {
	q := url.Values{"metadata": {url.QueryEscape(MetaInstance) + "=" + url.QueryEscape(instanceID)}, "state": {"running,paused"}}
	var items []Listed
	if err := c.Do(ctx, t, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	return &items[0], nil
}

func SandboxRunID(s *Listed) string {
	if s == nil || s.SandboxID == "" || s.StartedAt.IsZero() {
		return ""
	}
	return s.SandboxID + "@" + s.StartedAt.UTC().Format(time.RFC3339Nano)
}

func (c *Client) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (runID string, ok bool, err error) {
	s, err := c.Find(ctx, t, inst.ID)
	if err != nil {
		return "", false, err
	}
	if s == nil || s.State != "running" {
		return "", false, nil
	}
	id := SandboxRunID(s)
	return id, id != "", nil
}

func (c *Client) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := c.Find(ctx, t, inst.ID)
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.State {
	case "paused":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (c *Client) Connect(ctx context.Context, t sandbox.Target, sandboxID string) (Session, error) {
	var sess Session
	if err := c.Do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(sandboxID)+"/connect", map[string]any{"timeout": c.TTLSeconds()}, &sess); err != nil {
		return Session{}, err
	}
	if sess.SandboxID == "" {
		sess.SandboxID = sandboxID
	}
	return sess, nil
}

func (c *Client) CreateBody(tpl string, r provider.EnsureRequest, allow []string, policy *provider.NativeEgress) map[string]any {
	return map[string]any{
		"templateID": tpl,
		"timeout":    c.TTLSeconds(),
		"autoPause":  !r.Instance.IsEphemeral(),
		"metadata":   map[string]string{MetaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID},
		"network":    Network(allow, policy),
	}
}

func (c *Client) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if providerHandle != "" {
		err := c.Do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(providerHandle), nil, nil)
		if err == nil {
			return false, nil
		}
		if !NotFound(err) {
			return false, err
		}
	}
	token := ""
	for range 1000 {
		q := url.Values{
			"metadata": {url.QueryEscape(MetaInstance) + "=" + url.QueryEscape(inst.ID)},
			"state":    {"running,paused"},
			"limit":    {"100"},
		}
		if token != "" {
			q.Set("nextToken", token)
		}
		var items []Listed
		h, err := c.DoHeader(ctx, t, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items)
		if err != nil {
			return false, err
		}
		if len(items) > 0 {
			return false, nil
		}
		next := h.Get("X-Next-Token")
		if next == "" || next == token {
			return true, nil
		}
		token = next
	}
	return false, fmt.Errorf("%s: ephemeral absence verification exceeded safe pagination limit", c.prefix())
}

func (c *Client) Create(ctx context.Context, t sandbox.Target, body map[string]any) (Session, error) {
	var sess Session
	if err := c.Do(ctx, t, http.MethodPost, "/sandboxes", body, &sess); err != nil {
		return Session{}, err
	}
	return sess, nil
}

func (c *Client) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	s, err := c.Find(ctx, t, r.Instance.ID)
	if err != nil || s == nil {
		return err
	}
	if err := c.Do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.SandboxID), nil, nil); err != nil && !NotFound(err) {
		return err
	}
	return nil
}

func (c *Client) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	s, err := c.Find(ctx, t, inst.ID)
	if err != nil || s == nil {
		return err
	}
	if s.State != "running" {
		return sandbox.ErrSandboxPaused
	}
	return c.Do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.SandboxID)+"/timeout", map[string]any{"timeout": c.TTLSeconds()}, nil)
}

func (c *Client) SessionDeadline(ctx context.Context, t sandbox.Target, inst provider.Instance, limit time.Duration) (time.Time, bool, error) {
	if limit <= 0 {
		return time.Time{}, false, nil
	}
	s, err := c.Find(ctx, t, inst.ID)
	if err != nil || s == nil || s.State != "running" || s.StartedAt.IsZero() {
		return time.Time{}, false, err
	}
	return s.StartedAt.Add(limit).UTC(), true, nil
}

func (c *Client) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest, gate *sandbox.AttemptGate, tolerateUnavailable bool) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return gate.Do(ctx, key, func() error {
		return c.stopOnce(ctx, t, r, tolerateUnavailable)
	})
}

func (c *Client) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest, tolerateUnavailable bool) error {
	s, err := c.Find(ctx, t, r.Instance.ID)
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		for range MissingPolls {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: %s: confirm sandbox %s absent before stop: %w", provider.ErrStopNotDispatched, c.prefix(), r.Instance.ID, ctx.Err())
			case <-time.After(c.Interval()):
			}
			s, err = c.Find(ctx, t, r.Instance.ID)
			if err != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			if s != nil {
				break
			}
		}
		if s == nil {
			if r.AllowAbsent {
				return nil
			}
			return fmt.Errorf("%w: %s: %w (%s)", provider.ErrStopNotDispatched, c.prefix(), ErrSandboxMissing, r.Instance.ID)
		}
	}
	if s.State == "paused" {
		return nil
	}
	if r.ExpectedRunID != "" {
		cur := SandboxRunID(s)
		if cur == "" {
			return fmt.Errorf("%w: %s sandbox %s has no startedAt to verify expected run %s", provider.ErrStopNotDispatched, c.prefix(), r.Instance.ID, r.ExpectedRunID)
		}
		if cur != r.ExpectedRunID {
			return fmt.Errorf("%w: %s sandbox %s moved to run %s (expected %s)", provider.ErrStaleStop, c.prefix(), r.Instance.ID, cur, r.ExpectedRunID)
		}
	}
	if r.AllowStop != nil {
		allow, ferr := r.AllowStop(ctx)
		if ferr != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
		}
		if !allow {
			return provider.ErrStaleStop
		}
	}
	targetStartedAt := s.StartedAt
	err = c.Do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.SandboxID)+"/pause", nil, nil)
	if err != nil && !Conflict(err) && (!tolerateUnavailable || !Unavailable(err)) {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	missing := 0
	if tolerateUnavailable && Unavailable(err) {
		missing = MissingPolls
	}
	return c.WaitStateSince(ctx, t, r.Instance.ID, "paused", missing, targetStartedAt)
}

func (c *Client) WaitState(ctx context.Context, t sandbox.Target, instanceID, want string, missing int) error {
	return c.WaitStateSince(ctx, t, instanceID, want, missing, time.Time{})
}

func (c *Client) WaitStateSince(ctx context.Context, t sandbox.Target, instanceID, want string, missing int, stopStartedAt time.Time) error {
	for {
		s, err := c.Find(ctx, t, instanceID)
		if err != nil {
			return err
		}
		if s == nil && missing <= 0 {
			return fmt.Errorf("%s: the sandbox of %s disappeared while waiting for %s", c.prefix(), instanceID, want)
		}
		if s == nil {
			missing--
		} else if want == "paused" && !stopStartedAt.IsZero() && s.StartedAt.After(stopStartedAt) {
			return fmt.Errorf("%s: %w (%s: state=%s run=%s)", c.prefix(), ErrPauseSupersededRun, instanceID, s.State, SandboxRunID(s))
		} else if s.State == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: waiting for the sandbox of %s to become %s: %w", c.prefix(), instanceID, want, ctx.Err())
		case <-time.After(c.Interval()):
		}
	}
}

func TemplateName(image string, res provider.Resources) (name string, cpus, memMB int64) {
	cpus = max((res.CPUMillis+999)/1000, 1)
	memMB = max(res.MemoryBytes>>20, 512)
	memMB += memMB % 2
	sum := sha256.Sum256([]byte(image))
	return fmt.Sprintf("opengent-%s-c%d-m%d", hex.EncodeToString(sum[:6]), cpus, memMB), cpus, memMB
}

func (c *Client) WaitBuild(ctx context.Context, t sandbox.Target, templateID, buildID string, rec sandbox.Template, secrets ...string) error {
	for {
		var st TemplateBuild
		path := "/templates/" + url.PathEscape(templateID) + "/builds/" + url.PathEscape(buildID) + "/status?limit=0"
		if err := c.Do(ctx, t, http.MethodGet, path, nil, &st); err != nil {
			return err
		}
		switch st.Status {
		case "ready":
			rec.Status = "ready"
			c.Record(ctx, t, rec)
			return nil
		case "error", "failed":
			msg := "template build failed"
			if st.Reason != nil && st.Reason.Message != "" {
				msg = st.Reason.Message
			}
			return c.RecordFailure(ctx, t, rec, fmt.Errorf("%s: build of template %s: %s", c.prefix(), rec.Name, msg), secrets...)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: waiting for template %s: %w", c.prefix(), rec.Name, ctx.Err())
		case <-time.After(c.Interval()):
		}
	}
}

func (c *Client) Record(ctx context.Context, t sandbox.Target, rec sandbox.Template) {
	if c.Templates != nil {
		_ = c.Templates.RecordSandboxTemplate(ctx, t, rec)
	}
}

func (c *Client) RecordFailure(ctx context.Context, t sandbox.Target, rec sandbox.Template, err error, secrets ...string) error {
	err = sandbox.RedactError(err, append([]string{t.APIKey}, secrets...)...)
	rec.Status, rec.Error = "failed", err.Error()
	c.Record(ctx, t, rec)
	return err
}

func (c *Client) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	var alias struct {
		TemplateID string `json:"templateID"`
	}
	err := c.Do(ctx, t, http.MethodGet, "/templates/aliases/"+url.PathEscape(tpl.Name), nil, &alias)
	if NotFound(err) || (err == nil && alias.TemplateID == "") {
		return nil
	}
	if err != nil {
		return err
	}
	inUse, err := c.TemplateInUse(ctx, t, alias.TemplateID, tpl.Name)
	if err != nil {
		return err
	}
	if inUse {
		return sandbox.ErrTemplateInUse
	}
	if err := c.Do(ctx, t, http.MethodDelete, "/templates/"+url.PathEscape(alias.TemplateID), nil, nil); err != nil && !NotFound(err) {
		return err
	}
	return nil
}

func (c *Client) TemplateInUse(ctx context.Context, t sandbox.Target, templateID, name string) (bool, error) {
	token := ""
	for range 1000 {
		q := url.Values{"state": {"running,paused"}, "limit": {"100"}}
		if token != "" {
			q.Set("nextToken", token)
		}
		var items []struct {
			TemplateID string `json:"templateID"`
			Alias      string `json:"alias"`
		}
		h, err := c.DoHeader(ctx, t, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if it.TemplateID == templateID || it.Alias == name {
				return true, nil
			}
		}
		next := h.Get("X-Next-Token")
		if next == "" || next == token || len(items) == 0 {
			return false, nil
		}
		token = next
	}
	return true, nil
}
