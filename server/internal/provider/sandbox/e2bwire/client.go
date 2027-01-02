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
	"maps"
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
	APIKeyHeader           = "X-API-KEY"
	EnvdPort               = 49983
	MetaInstance           = "opengent.instance"
	MetaTemplate           = "opengent.template"
	MetaTenant             = "opengent.tenant"
	CallTimeout            = 60 * time.Second
	MissingPolls           = 30
	maxAbsencePollInterval = 500 * time.Millisecond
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
	Metadata   map[string]string `json:"metadata"`
	TemplateID string            `json:"templateID"`
	Alias      string            `json:"alias"`
	SandboxID  string            `json:"sandboxID"`
	State      string            `json:"state"`
	StartedAt  time.Time         `json:"startedAt"`
}

type Session struct {
	TemplateID      string  `json:"templateID,omitempty"`
	SandboxID       string  `json:"sandboxID"`
	EnvdAccessToken string  `json:"envdAccessToken"`
	Domain          *string `json:"domain"`
}

type TemplateBuild struct {
	TemplateID string    `json:"templateID"`
	BuildID    string    `json:"buildID"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"createdAt"`
	Reason     *struct {
		Message string `json:"message"`
	} `json:"reason"`
}

type Client struct {
	Prefix           string
	EnvdRoute        RouteMode
	AbsencePolls     int
	BuildOnlyLookup  bool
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

func (c *Client) absencePollInterval() time.Duration {
	return min(c.Interval(), maxAbsencePollInterval)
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return resp.Header, fmt.Errorf("%s: read response body: %w", c.prefix(), err)
	}
	if len(raw) > 4<<20 {
		return resp.Header, fmt.Errorf("%s: oversized response", c.prefix())
	}
	if resp.StatusCode >= 300 {
		e := &APIError{Prefix: c.prefix(), Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		e.Status, e.Prefix = resp.StatusCode, c.prefix()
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

const maxListPages = 1000

func (c *Client) list(ctx context.Context, t sandbox.Target, instanceID string, visit func(Listed) error) error {
	q := url.Values{"limit": {"100"}}
	if instanceID != "" {
		q.Set("metadata", url.Values{MetaInstance: {instanceID}}.Encode())
	}
	seen := make(map[string]bool)
	for range maxListPages {
		var items []Listed
		h, err := c.DoHeader(ctx, t, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items)
		if err != nil {
			return err
		}
		if items == nil {
			return fmt.Errorf("%s: missing sandbox list", c.prefix())
		}
		for _, item := range items {
			if err := visit(item); err != nil {
				return err
			}
		}
		values := h.Values("X-Next-Token")
		if len(values) == 0 || len(values) == 1 && values[0] == "" {
			return nil
		}
		next := values[0]
		if len(values) != 1 || strings.TrimSpace(next) != next || seen[next] {
			return fmt.Errorf("%s: ambiguous or repeated sandbox pagination token", c.prefix())
		}
		seen[next] = true
		q.Set("nextToken", next)
	}
	return fmt.Errorf("%s: sandbox pagination exceeded safe limit", c.prefix())
}

func ValidID(id string) bool {
	return id != "" && id != "." && id != ".." && url.PathEscape(id) == id && !strings.ContainsAny(id, "@:+&=$")
}

func (c *Client) Find(ctx context.Context, t sandbox.Target, instanceID string) (*Listed, error) {
	return c.FindInstance(ctx, t, provider.Instance{ID: instanceID, TenantID: t.TenantID})
}

func (c *Client) FindInstance(ctx context.Context, t sandbox.Target, inst provider.Instance) (*Listed, error) {
	tenant := inst.TenantID
	if tenant == "" {
		tenant = t.TenantID
	}
	if tenant == "" || inst.ID == "" || t.TenantID != "" && tenant != t.TenantID || inst.TargetID != "" && t.ID != "" && inst.TargetID != t.ID {
		return nil, fmt.Errorf("%s: missing or conflicting sandbox ownership", c.prefix())
	}
	var found *Listed
	err := c.list(ctx, t, inst.ID, func(item Listed) error {
		if !ValidID(item.SandboxID) || item.Metadata[MetaInstance] != inst.ID || item.Metadata[MetaTenant] != tenant {
			return fmt.Errorf("%s: sandbox ownership could not be verified for %s", c.prefix(), inst.ID)
		}
		if item.State != "running" && item.State != "paused" {
			return fmt.Errorf("%s: unrecognized sandbox state for %s", c.prefix(), inst.ID)
		}
		if found != nil {
			return fmt.Errorf("%s: multiple sandbox records for %s require reconciliation", c.prefix(), inst.ID)
		}
		found = &item
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

func (c *Client) findAfterDelay(ctx context.Context, t sandbox.Target, inst provider.Instance, retries int) (*Listed, error) {
	for {
		s, err := c.FindInstance(ctx, t, inst)
		if err != nil || s != nil || retries == 0 {
			return s, err
		}
		retries--
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.Interval()):
		}
	}
}

func SandboxRunID(s *Listed) string {
	if s == nil || s.SandboxID == "" || s.StartedAt.IsZero() {
		return ""
	}
	return s.SandboxID + "@" + s.StartedAt.UTC().Format(time.RFC3339Nano)
}

func (c *Client) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (runID string, ok bool, err error) {
	s, err := c.FindInstance(ctx, t, inst)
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
	s, err := c.FindInstance(ctx, t, inst)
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

func (c *Client) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	s, err := c.FindInstance(ctx, t, inst)
	if err != nil || s == nil {
		return "", false, err
	}
	return s.SandboxID, true, nil
}

func (c *Client) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, fmt.Errorf("%s: provider handle is required to inspect state", c.prefix())
	}
	s, err := c.FindByHandle(ctx, t, inst, handle)
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	if s == nil {
		return sandbox.HandleStateAbsent, nil
	}
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "running":
		return sandbox.HandleStateRunning, nil
	case "paused", "stopped":
		return sandbox.HandleStateStopped, nil
	case "deleted", "terminated", "destroyed":
		return sandbox.HandleStateAbsent, nil
	case "starting", "provisioning", "pending", "creating", "pausing", "stopping", "resuming", "deleting", "terminating":
		return sandbox.HandleStateTransitioning, nil
	case "failed", "error":
		return sandbox.HandleStateFailed, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}

func (c *Client) Connect(ctx context.Context, t sandbox.Target, sandboxID string) (Session, error) {
	var sess Session
	if err := c.Do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(sandboxID)+"/connect", map[string]any{"timeout": c.TTLSeconds()}, &sess); err != nil {
		return Session{}, err
	}
	if sess.SandboxID == "" {
		sess.SandboxID = sandboxID
	} else if sess.SandboxID != sandboxID {
		return Session{}, fmt.Errorf("%s: connect returned a different sandbox", c.prefix())
	}
	return sess, nil
}

func (c *Client) CreateBody(tpl string, r provider.EnsureRequest, allow []string, policy *provider.NativeEgress) map[string]any {
	return map[string]any{
		"templateID": tpl,
		"timeout":    c.TTLSeconds(),
		"autoPause":  !r.Instance.IsEphemeral(),
		"metadata":   map[string]string{MetaInstance: r.Instance.ID, MetaTenant: r.Instance.TenantID, MetaTemplate: tpl},
		"network":    Network(allow, policy),
	}
}

func (c *Client) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if providerHandle != "" {
		if absent, err := c.handleAbsent(ctx, t, inst, providerHandle); err != nil || !absent {
			return false, err
		}
	}
	s, err := c.findForDeletion(ctx, t, inst)
	if err != nil || s != nil {
		return false, err
	}
	if c.AbsencePolls > 0 && providerHandle != "" {
		return c.handleAbsent(ctx, t, inst, providerHandle)
	}
	return true, nil
}

func (c *Client) FindByHandle(ctx context.Context, t sandbox.Target, inst provider.Instance, handle string) (*Listed, error) {
	handle = strings.TrimSpace(handle)
	if !ValidID(handle) {
		return nil, fmt.Errorf("%s: invalid sandbox handle %q", c.prefix(), handle)
	}
	tenant := inst.TenantID
	if tenant == "" {
		tenant = t.TenantID
	}
	if tenant == "" || inst.ID == "" || t.TenantID != "" && tenant != t.TenantID || inst.TargetID != "" && t.ID != "" && inst.TargetID != t.ID {
		return nil, fmt.Errorf("%s: missing or conflicting sandbox ownership", c.prefix())
	}
	var item Listed
	err := c.Do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(handle), nil, &item)
	if NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if item.SandboxID == "" || item.SandboxID != handle {
		return nil, fmt.Errorf("%s: sandbox handle mismatch: got %q, want %q", c.prefix(), item.SandboxID, handle)
	}
	if item.Metadata[MetaInstance] != inst.ID || item.Metadata[MetaTenant] != tenant {
		return nil, fmt.Errorf("%s: sandbox handle ownership could not be verified for %s", c.prefix(), handle)
	}
	return &item, nil
}

func (c *Client) ActivateByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, templateName func(string, provider.Resources) (string, int64, int64)) (Session, error) {
	handle := strings.TrimSpace(r.ExpectedProviderHandle)
	s, err := c.FindByHandle(ctx, t, r.Instance, handle)
	if err != nil {
		return Session{}, err
	}
	if s == nil {
		return Session{}, fmt.Errorf("%s: %w (%s)", c.prefix(), ErrSandboxMissing, handle)
	}
	var sess Session
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "running":
		if r.Image != "" && templateName != nil {
			sess, err = c.ResumeSession(ctx, t, s, r, templateName)
		} else {
			sess, err = c.connectOwned(ctx, t, s, s.Metadata[MetaTemplate])
		}
		if err != nil {
			return Session{}, err
		}
	case "paused":
		if r.Image != "" && templateName != nil {
			sess, err = c.ResumeSession(ctx, t, s, r, templateName)
		} else {
			sess, err = c.connectOwned(ctx, t, s, s.Metadata[MetaTemplate])
		}
		if err != nil {
			return Session{}, err
		}
	default:
		return Session{}, fmt.Errorf("%s: sandbox %s is not running (state=%q)", c.prefix(), handle, s.State)
	}
	if sess.SandboxID != handle {
		return Session{}, fmt.Errorf("%s: sandbox handle mismatch after connect: got %q, want %q", c.prefix(), sess.SandboxID, handle)
	}
	cur, err := c.FindByHandle(ctx, t, r.Instance, handle)
	if err != nil {
		return Session{}, err
	}
	if cur == nil || cur.SandboxID != handle || strings.ToLower(strings.TrimSpace(cur.State)) != "running" {
		state := ""
		if cur != nil {
			state = cur.State
		}
		return Session{}, fmt.Errorf("%s: sandbox %s is not confirmed running (state=%q)", c.prefix(), handle, state)
	}
	return sess, nil
}

func (c *Client) handleAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, id string) (bool, error) {
	if !ValidID(id) {
		return false, fmt.Errorf("%s: invalid sandbox handle", c.prefix())
	}
	var handle Listed
	err := c.Do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(id), nil, &handle)
	if NotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	tenant := inst.TenantID
	if tenant == "" {
		tenant = t.TenantID
	}
	if handle.SandboxID != id || handle.Metadata[MetaInstance] != inst.ID || handle.Metadata[MetaTenant] != tenant {
		return false, fmt.Errorf("%s: sandbox handle ownership could not be verified", c.prefix())
	}
	switch strings.ToLower(strings.TrimSpace(handle.State)) {
	case "deleted", "terminated", "destroyed":
		return true, nil
	default:
		return false, nil
	}
}

func (c *Client) ResumeSession(ctx context.Context, t sandbox.Target, s *Listed, r provider.EnsureRequest, templateName func(string, provider.Resources) (string, int64, int64)) (Session, error) {
	name, cpus, mem := templateName(r.Image, r.Resources)
	rec := sandbox.Template{Name: name, Image: r.Image, CPUCount: cpus, MemoryMB: mem}
	if err := sandbox.ObserveTemplate(ctx, c.Templates, t, &rec); err != nil {
		return Session{}, err
	}
	expected := s.Metadata[MetaTemplate]
	if prior := rec.Prior; prior != nil && prior.Bound {
		if !ValidID(prior.ResourceID) {
			return Session{}, sandbox.ErrTemplateIdentity
		}
		expected = prior.ResourceID
	}
	return c.connectOwned(ctx, t, s, expected)
}

func (s *Listed) verifyTemplate(expected string) error {
	if pinned, ok := s.Metadata[MetaTemplate]; ok && (!ValidID(pinned) || pinned != s.TemplateID) {
		return sandbox.ErrTemplateIdentity
	}
	if (expected != "" && s.TemplateID != expected) || (s.TemplateID != "" && !ValidID(s.TemplateID)) {
		return sandbox.ErrTemplateIdentity
	}
	return nil
}

func (c *Client) connectOwned(ctx context.Context, t sandbox.Target, s *Listed, expected string) (Session, error) {
	if err := s.verifyTemplate(expected); err != nil {
		return Session{}, err
	}
	sess, err := c.Connect(ctx, t, s.SandboxID)
	if err != nil {
		return Session{}, err
	}
	if sess.TemplateID != "" && s.TemplateID != "" && sess.TemplateID != s.TemplateID {
		return Session{}, sandbox.ErrTemplateIdentity
	}
	if sess.TemplateID == "" {
		sess.TemplateID = s.TemplateID
	}
	return sess, nil
}

func (c *Client) Create(ctx context.Context, t sandbox.Target, body map[string]any) (Session, error) {
	expected, _ := body["templateID"].(string)
	if !ValidID(expected) {
		return Session{}, sandbox.ErrTemplateIdentity
	}
	var sess Session
	createErr := c.Do(ctx, t, http.MethodPost, "/sandboxes", body, &sess)
	if createErr != nil {
		var apiErr *APIError
		if errors.As(createErr, &apiErr) && apiErr.Status < 500 && apiErr.Status != http.StatusConflict && apiErr.Status != http.StatusRequestTimeout && apiErr.Status != http.StatusTooManyRequests {
			return Session{}, createErr
		}
	}
	metadata, _ := body["metadata"].(map[string]string)
	inst := provider.Instance{ID: metadata[MetaInstance], TenantID: metadata[MetaTenant], TargetID: t.ID}
	owned, err := c.findAfterDelay(ctx, t, inst, 2)
	if err != nil {
		return Session{}, errors.Join(createErr, err)
	}
	if owned == nil {
		if createErr != nil {
			return Session{}, createErr
		}
		return Session{}, fmt.Errorf("%s: created sandbox ownership could not be confirmed", c.prefix())
	}
	if sess.SandboxID != "" && sess.SandboxID != owned.SandboxID {
		return Session{}, fmt.Errorf("%s: create response conflicts with the uniquely owned sandbox", c.prefix())
	}
	if sess.TemplateID != "" && sess.TemplateID != expected {
		return Session{}, sandbox.ErrTemplateIdentity
	}
	if createErr != nil || sess.SandboxID == "" {
		return c.connectOwned(ctx, t, owned, expected)
	}
	if err := owned.verifyTemplate(expected); err != nil {
		return Session{}, err
	}
	sess.TemplateID = expected
	return sess, nil
}

func (c *Client) findForDeletion(ctx context.Context, t sandbox.Target, inst provider.Instance) (*Listed, error) {
	check := *c
	if c.AbsencePolls > 0 {
		check.PollInterval = c.absencePollInterval()
	}
	return check.findAfterDelay(ctx, t, inst, max(c.AbsencePolls, 2))
}

func (c *Client) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		s, err := c.FindByHandle(ctx, t, r.Instance, handle)
		if err != nil || s == nil {
			return err
		}
		if err := c.Do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(handle), nil, nil); err != nil && !NotFound(err) {
			return err
		}
		return nil
	}
	s, err := c.findForDeletion(ctx, t, r.Instance)
	if err != nil || s == nil {
		return err
	}
	if r.OnDiscoveredHandle != nil {
		r.OnDiscoveredHandle(s.SandboxID)
		return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, s.SandboxID)
	}
	deleteErr := c.Do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.SandboxID), nil, nil)
	if deleteErr != nil && !NotFound(deleteErr) {
		var apiErr *APIError
		if errors.As(deleteErr, &apiErr) && apiErr.Status < 500 && apiErr.Status != http.StatusConflict && apiErr.Status != http.StatusRequestTimeout && apiErr.Status != http.StatusTooManyRequests {
			return deleteErr
		}
	}
	absent, err := c.VerifyEphemeralAbsent(ctx, t, r.Instance, s.SandboxID)
	if err != nil {
		return errors.Join(deleteErr, err)
	}
	if !absent {
		if deleteErr != nil {
			return deleteErr
		}
		return fmt.Errorf("%s: sandbox still present after delete", c.prefix())
	}
	return nil
}

func (c *Client) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	s, err := c.FindInstance(ctx, t, inst)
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
	s, err := c.FindInstance(ctx, t, inst)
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
	var (
		s   *Listed
		err error
	)
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		s, err = c.FindByHandle(ctx, t, r.Instance, handle)
	} else {
		check := *c
		check.PollInterval = c.absencePollInterval()
		s, err = check.findAfterDelay(ctx, t, r.Instance, MissingPolls)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w: %s: %w (%s)", provider.ErrStopNotDispatched, c.prefix(), ErrSandboxMissing, r.Instance.ID)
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
	return c.waitState(ctx, t, r.Instance, s.SandboxID, "paused", missing, targetStartedAt)
}

func (c *Client) WaitState(ctx context.Context, t sandbox.Target, instanceID, want string, missing int) error {
	return c.WaitStateSince(ctx, t, instanceID, want, missing, time.Time{})
}

func (c *Client) WaitStateSince(ctx context.Context, t sandbox.Target, instanceID, want string, missing int, stopStartedAt time.Time) error {
	return c.waitState(ctx, t, provider.Instance{ID: instanceID, TenantID: t.TenantID}, "", want, missing, stopStartedAt)
}

func (c *Client) waitState(ctx context.Context, t sandbox.Target, inst provider.Instance, sandboxID, want string, missing int, stopStartedAt time.Time) error {
	instanceID := inst.ID
	for {
		s, err := c.FindInstance(ctx, t, inst)
		if err != nil {
			return err
		}
		if s == nil && missing <= 0 {
			return fmt.Errorf("%s: the sandbox of %s disappeared while waiting for %s", c.prefix(), instanceID, want)
		}
		wait := c.Interval()
		if s == nil {
			missing--
			wait = c.absencePollInterval()
		} else if sandboxID != "" && s.SandboxID != sandboxID || want == "paused" && !stopStartedAt.IsZero() && !s.StartedAt.Equal(stopStartedAt) {
			return fmt.Errorf("%s: %w (%s: state=%s run=%s)", c.prefix(), ErrPauseSupersededRun, instanceID, s.State, SandboxRunID(s))
		} else if s.State == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: waiting for the sandbox of %s to become %s: %w", c.prefix(), instanceID, want, ctx.Err())
		case <-time.After(wait):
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

func (c *Client) StartBuild(ctx context.Context, t sandbox.Target, rec sandbox.Template, auth *provider.RegistryAuth, secrets ...string) error {
	if registry, ok := c.Templates.(sandbox.TemplateRegistry); ok {
		if err := registry.ClaimSandboxTemplateBuild(ctx, t, rec); err != nil {
			return fmt.Errorf("%s: cannot claim template build: %w", c.prefix(), err)
		}
	}
	start := map[string]any{"fromImage": rec.Image}
	if auth.Robot() {
		start["fromImageRegistry"] = map[string]any{"type": "registry", "username": auth.Username, "password": auth.Password}
	}
	if err := c.Do(ctx, t, http.MethodPost, "/v2/templates/"+url.PathEscape(rec.ResourceID)+"/builds/"+url.PathEscape(rec.BuildID), start, nil); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusBadRequest || apiErr.Status == http.StatusUnprocessableEntity) {
			return c.RecordFailure(ctx, t, rec, err, secrets...)
		}
		err = sandbox.RedactError(err, append([]string{t.APIKey}, secrets...)...)
		return fmt.Errorf("%s: template build start unconfirmed, reconciliation required: %w", c.prefix(), err)
	}
	return c.WaitBuild(ctx, t, rec.ResourceID, rec.BuildID, rec, secrets...)
}

func (c *Client) BuildStatus(ctx context.Context, t sandbox.Target, templateID, buildID string) (TemplateBuild, error) {
	if !ValidID(templateID) || !ValidID(buildID) {
		return TemplateBuild{}, sandbox.ErrTemplateIdentity
	}
	var st TemplateBuild
	path := "/templates/" + url.PathEscape(templateID) + "/builds/" + url.PathEscape(buildID) + "/status?limit=0"
	if err := c.Do(ctx, t, http.MethodGet, path, nil, &st); err != nil {
		return TemplateBuild{}, err
	}
	if (st.TemplateID != "" && st.TemplateID != templateID) || (st.BuildID != "" && st.BuildID != buildID) {
		return TemplateBuild{}, sandbox.ErrTemplateIdentity
	}
	st.Status = strings.ToLower(st.Status)
	return st, nil
}

func (c *Client) ResumeBuild(ctx context.Context, t sandbox.Target, rec sandbox.Template, auth *provider.RegistryAuth, secrets ...string) error {
	prior := rec.Prior
	if prior == nil || !prior.Bound || prior.Status != "building" {
		return sandbox.ErrTemplateIdentity
	}
	rec.ResourceID, rec.BuildID = prior.ResourceID, prior.BuildID
	st, err := c.BuildStatus(ctx, t, rec.ResourceID, rec.BuildID)
	if err != nil {
		return sandbox.RedactError(err, secrets...)
	}
	if st.Status == "waiting" {
		return c.StartBuild(ctx, t, rec, auth, secrets...)
	}
	return c.waitForBuild(ctx, t, rec, st, secrets...)
}

func (c *Client) WaitBuild(ctx context.Context, t sandbox.Target, templateID, buildID string, rec sandbox.Template, secrets ...string) error {
	st, err := c.BuildStatus(ctx, t, templateID, buildID)
	if err != nil {
		return sandbox.RedactError(err, secrets...)
	}
	rec.ResourceID, rec.BuildID = templateID, buildID
	return c.waitForBuild(ctx, t, rec, st, secrets...)
}

func (c *Client) waitForBuild(ctx context.Context, t sandbox.Target, rec sandbox.Template, st TemplateBuild, secrets ...string) error {
	for {
		switch st.Status {
		case "ready":
			if err := c.VerifyTemplateAlias(ctx, t, rec.Name, rec.ResourceID); err != nil {
				return sandbox.RedactError(err, secrets...)
			}
			rec.Status = "ready"
			return sandbox.RecordTemplate(ctx, c.Templates, t, rec)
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
		var err error
		st, err = c.BuildStatus(ctx, t, rec.ResourceID, rec.BuildID)
		if err != nil {
			return sandbox.RedactError(err, secrets...)
		}
	}
}

func (c *Client) RecordFailure(ctx context.Context, t sandbox.Target, rec sandbox.Template, err error, secrets ...string) error {
	err = sandbox.RedactError(err, append([]string{t.APIKey}, secrets...)...)
	if rec.ResourceID == "" && Conflict(err) {
		return err
	}
	rec.Status, rec.Error = "failed", err.Error()
	return errors.Join(err, sandbox.RecordTemplate(ctx, c.Templates, t, rec))
}

func (c *Client) LookupTemplateID(ctx context.Context, t sandbox.Target, name string) (string, error) {
	if !ValidID(name) {
		return "", sandbox.ErrTemplateIdentity
	}
	var alias struct {
		TemplateID string `json:"templateID"`
	}
	err := c.Do(ctx, t, http.MethodGet, "/templates/aliases/"+url.PathEscape(name), nil, &alias)
	if NotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !ValidID(alias.TemplateID) {
		return "", sandbox.ErrTemplateIdentity
	}
	return alias.TemplateID, nil
}

func (c *Client) LookupTemplateForBuild(ctx context.Context, t sandbox.Target, rec sandbox.Template) (string, error) {
	prior := rec.Prior
	if prior != nil && prior.Bound && !ValidID(prior.ResourceID) {
		return "", fmt.Errorf("%s: registered template ID unavailable, reconciliation required: %w", c.prefix(), sandbox.ErrTemplateIdentity)
	}
	id, err := c.LookupTemplateID(ctx, t, rec.Name)
	if err != nil || prior == nil || !prior.Bound {
		return id, err
	}
	if prior.CredentialChanged && (id == "" || prior.Status != "ready" || prior.ResourceID != id) {
		return "", fmt.Errorf("%s: template account changed, reconciliation required: %w", c.prefix(), sandbox.ErrTemplateIdentity)
	}
	if id != "" && id != prior.ResourceID {
		return "", fmt.Errorf("%s: template alias changed, reconciliation required: %w", c.prefix(), sandbox.ErrTemplateIdentity)
	}
	if id == "" && prior.Status == "ready" {
		rec.ResourceID, rec.BuildID = prior.ResourceID, prior.BuildID
		if err := c.confirmTemplateAbsent(ctx, t, rec); err != nil || c.BuildOnlyLookup {
			return "", err
		}
		return "", c.ConfirmAliasAbsent(ctx, t, rec.Name)
	}
	return id, nil
}

// external: E2B and CubeSandbox may hide the alias while the registered template still exists.
func (c *Client) LookupTemplateDetail(ctx context.Context, t sandbox.Target, rec *sandbox.Template, detail any) (string, error) {
	id, err := c.LookupTemplateForBuild(ctx, t, *rec)
	if err != nil {
		return "", err
	}
	prior := rec.Prior
	if id != "" {
		return id, c.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(id), nil, detail)
	}
	if prior == nil || !prior.Bound || prior.Status == "building" {
		return "", nil
	}
	if prior.Status == "ready" {
		rec.ConfirmedAbsentID = prior.ResourceID
		return "", nil
	}
	if prior.Status != "failed" {
		return "", sandbox.ErrTemplateIdentity
	}
	err = c.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(prior.ResourceID), nil, detail)
	if NotFound(err) {
		if err := c.ConfirmAliasAbsent(ctx, t, rec.Name); err != nil {
			return "", err
		}
		rec.ConfirmedAbsentID = prior.ResourceID
		return "", nil
	}
	return prior.ResourceID, err
}

func (c *Client) VerifyTemplateAlias(ctx context.Context, t sandbox.Target, name, expectedID string) error {
	id, err := c.LookupTemplateID(ctx, t, name)
	if err != nil {
		return err
	}
	if id == "" || id != expectedID {
		return sandbox.ErrTemplateIdentity
	}
	return nil
}

// external: E2B can create a new build on an existing template, whose owner retains deletion rights.
func (c *Client) RecordBuild(ctx context.Context, t sandbox.Target, rec *sandbox.Template, previousID, templateID, buildID string) error {
	if !ValidID(templateID) || !ValidID(buildID) {
		return sandbox.ErrTemplateIdentity
	}
	prior := rec.Prior
	switch {
	case prior == nil || !prior.Bound:
		if templateID == previousID {
			return sandbox.ErrTemplateIdentity
		}
	case prior.CredentialChanged || !ValidID(prior.ResourceID):
		return sandbox.ErrTemplateIdentity
	case templateID == prior.ResourceID:
		if prior.Status != "failed" || !ValidID(prior.BuildID) || prior.BuildID == buildID {
			return sandbox.ErrTemplateIdentity
		}
	case rec.ConfirmedAbsentID != prior.ResourceID || (prior.Status != "failed" && prior.Status != "ready"):
		return sandbox.ErrTemplateIdentity
	}
	rec.ResourceID, rec.BuildID, rec.Status = templateID, buildID, "building"
	return sandbox.RecordTemplate(ctx, c.Templates, t, *rec)
}

func (c *Client) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	if !ValidID(tpl.ResourceID) || (c.BuildOnlyLookup && tpl.BuildID != "" && !ValidID(tpl.BuildID)) {
		return sandbox.ErrTemplateIdentity
	}
	for attempt := 0; ; attempt++ {
		id, err := c.LookupTemplateID(ctx, t, tpl.Name)
		if err != nil {
			return err
		}
		if id == "" && !tpl.ConfigurationChanged {
			return c.confirmTemplateAbsent(ctx, t, tpl)
		}
		if id != tpl.ResourceID {
			return sandbox.ErrTemplateIdentity
		}
		inUse, err := c.TemplateInUse(ctx, t, id, tpl.Name)
		if err != nil {
			return err
		}
		if inUse {
			return sandbox.ErrTemplateInUse
		}
		err = c.Do(ctx, t, http.MethodDelete, "/templates/"+url.PathEscape(tpl.ResourceID), nil, nil)
		if Conflict(err) && attempt == 0 {
			continue
		}
		if err != nil && !NotFound(err) {
			return err
		}
		// external: SPACE only offers alias lookup for legacy records without a build ID.
		if err == nil && c.BuildOnlyLookup && tpl.BuildID == "" {
			return c.ConfirmAliasAbsent(ctx, t, tpl.Name)
		}
		return c.confirmTemplateAbsent(ctx, t, tpl)
	}
}

func (c *Client) ConfirmAliasAbsent(ctx context.Context, t sandbox.Target, name string) error {
	remaining, err := c.LookupTemplateID(ctx, t, name)
	if err != nil {
		return err
	}
	if remaining != "" {
		return sandbox.ErrTemplateIdentity
	}
	return nil
}

func (c *Client) confirmTemplateAbsent(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	var err error
	if c.BuildOnlyLookup {
		_, err = c.BuildStatus(ctx, t, tpl.ResourceID, tpl.BuildID)
		// external: SPACE can drop a build while the template alias is still published.
		if NotFound(err) {
			return c.ConfirmAliasAbsent(ctx, t, tpl.Name)
		}
	} else {
		err = c.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(tpl.ResourceID), nil, nil)
	}
	if NotFound(err) {
		return nil
	}
	if err == nil {
		return sandbox.ErrTemplateIdentity
	}
	return err
}

var errTemplateInUseFound = errors.New("e2bwire: template in use")

func (c *Client) TemplateInUse(ctx context.Context, t sandbox.Target, templateID, name string) (bool, error) {
	err := c.list(ctx, t, "", func(item Listed) error {
		if item.TemplateID == "" && strings.TrimSpace(item.Alias) == "" || item.TemplateID != "" && !ValidID(item.TemplateID) {
			return sandbox.ErrTemplateIdentity
		}
		if templateID != "" && item.TemplateID == templateID || name != "" && item.Alias == name {
			return errTemplateInUseFound
		}
		return nil
	})
	if errors.Is(err, errTemplateInUseFound) {
		return true, nil
	}
	return false, err
}

func (c *Client) StartRuntime(ctx context.Context, t sandbox.Target, inst provider.Instance, sess Session, script string, env map[string]string, pins []string, token string) error {
	if sess.TemplateID != "" {
		if err := c.verifyRuntime(ctx, t, inst, sess); err != nil {
			return err
		}
	}
	if err := c.RunScript(ctx, t, sess, script, env, pins); err != nil || token == "" {
		return err
	}
	return c.deliverVerified(ctx, t, inst, sess, token)
}

func (c *Client) verifyRuntime(ctx context.Context, t sandbox.Target, inst provider.Instance, sess Session) error {
	current, err := c.FindInstance(ctx, t, inst)
	if err != nil {
		return err
	}
	if current == nil || current.State != "running" || current.SandboxID != sess.SandboxID {
		return sandbox.ErrNoRunningSandbox
	}
	return current.verifyTemplate(sess.TemplateID)
}

func (c *Client) deliverVerified(ctx context.Context, t sandbox.Target, inst provider.Instance, sess Session, token string) error {
	if err := c.verifyRuntime(ctx, t, inst, sess); err != nil {
		return err
	}
	return c.sendToken(ctx, t, sess, token)
}

func SessionCap(t sandbox.Target) time.Duration {
	if v := t.Options[domain.SandboxOptionSessionCap]; v != "" {
		if c, err := domain.ParseSandboxSessionCap(v); err == nil {
			return c
		}
	}
	return 0
}

type EnsureSpec struct {
	Allow           []string
	StartScript     string
	TemplateName    func(string, provider.Resources) (string, int64, int64)
	BeforeCreate    func(provider.EnsureRequest) error
	PrepareTemplate func(context.Context, sandbox.Target, provider.EnsureRequest) (string, error)
}

func (c *Client) EnsureWithToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string, spec EnsureSpec) error {
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		sess, err := c.ActivateByHandle(ctx, t, r, spec.TemplateName)
		if err != nil {
			return err
		}
		if token != "" || len(r.Env) > 0 {
			addrs := sandbox.PlatformAddrs(r.Env, spec.Allow)
			eg, egErr := c.PlatformEgress(ctx, addrs)
			env := r.Env
			if egErr != nil {
				env = maps.Clone(r.Env)
				if env == nil {
					env = map[string]string{}
				}
				env[KeepPinsEnv] = "1"
			}
			if err := c.StartRuntime(ctx, t, r.Instance, sess, spec.StartScript, env, eg.Pins, token); err != nil {
				return err
			}
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(sess.SandboxID)
		}
		return nil
	}
	s, err := c.FindInstance(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	addrs := sandbox.PlatformAddrs(r.Env, spec.Allow)
	var sess Session
	var eg PlatformEgress
	env := r.Env
	if s != nil {
		sess, err = c.ResumeSession(ctx, t, s, r, spec.TemplateName)
		if err != nil {
			return err
		}
		var egErr error
		eg, egErr = c.PlatformEgress(ctx, addrs)
		if egErr != nil {
			env = maps.Clone(r.Env)
			if env == nil {
				env = map[string]string{}
			}
			env[KeepPinsEnv] = "1"
		}
	} else {
		if !r.AllowCreateData {
			return fmt.Errorf("%s: %w (%s)", c.prefix(), ErrSandboxMissing, r.Instance.ID)
		}
		if spec.BeforeCreate != nil {
			if err := spec.BeforeCreate(r); err != nil {
				return err
			}
		}
		if eg, err = c.PlatformEgress(ctx, addrs); err != nil {
			return err
		}
		tpl, err := spec.PrepareTemplate(ctx, t, r)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		sess, err = c.Create(ctx, t, c.CreateBody(tpl, r, eg.Allow, nil))
		if err != nil {
			return err
		}
	}
	if err := c.StartRuntime(ctx, t, r.Instance, sess, spec.StartScript, env, eg.Pins, token); err != nil {
		return err
	}
	if r.OnCreatedHandle != nil && sess.SandboxID != "" {
		r.OnCreatedHandle(sess.SandboxID)
	}
	return nil
}

func (c *Client) DeliverToken(ctx context.Context, t sandbox.Target, instance provider.Instance, token string) error {
	if token == "" {
		return nil
	}
	s, err := c.FindInstance(ctx, t, instance)
	if err != nil {
		return err
	}
	if s == nil || s.State != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	sess, err := c.connectOwned(ctx, t, s, s.TemplateID)
	if err != nil {
		return err
	}
	return c.deliverVerified(ctx, t, instance, sess, token)
}

func (c *Client) sendToken(ctx context.Context, t sandbox.Target, sess Session, token string) error {
	env := map[string]string{TokenDeliveryEnv: token}
	err := c.RunScript(ctx, t, sess, DeliverBootstrapTokenScript, env, nil)
	return sandbox.RedactError(err, token)
}
