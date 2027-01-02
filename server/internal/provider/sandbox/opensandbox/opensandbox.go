package opensandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const apiKeyHeader = "OPEN-SANDBOX-API-KEY"

const (
	metaInstance     = "opengent.instance"
	metaTenant       = "opengent.tenant"
	metaProject      = "opengent.project"
	metaTarget       = "opengent.target"
	metaStorage      = "opengent.storage"
	retainedStorage  = "retained-v1"
	ephemeralStorage = "ephemeral-v1"
)

// external: OpenSandbox 1.1.1 has no public volume-delete API.
var ErrDataCleanupRequired = errors.New("opensandbox: DATA_CLEANUP_REQUIRED: persistent volumes are retained; verified backend volume cleanup is required")

var ErrDispatchRejected = errors.New("opensandbox: dispatch rejected")

var defaultEntrypoint = []string{"sh", "-c", openSandboxBootstrapScript}

type Driver struct {
	Allow          []string
	HTTP           *http.Client
	PollInterval   time.Duration
	Entrypoint     []string
	ExecdPort      int
	VerifyDispatch func(context.Context, sandbox.Target, provider.Instance, uint64) error
	WithDispatch   func(context.Context, sandbox.Target, provider.Instance, string, uint64, func(context.Context) error) error

	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.DataKeeper                = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.EnsureTokenDriver         = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

func (*Driver) SupportsMigrationHandles() bool { return true }

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverOpenSandbox)
	return desc
}

func (d *Driver) KeepsData() bool { return true }

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: true, PortPreview: true, Ephemeral: false, Fork: false,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

type sandboxInfo struct {
	ID       string            `json:"id"`
	Metadata map[string]string `json:"metadata"`
	Status   struct {
		State   string `json:"state"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"status"`
}

type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("opensandbox: HTTP %d %s %s", e.Status, e.Code, e.Message)
}

func (d *Driver) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return http.DefaultClient
}

func (d *Driver) verifyDispatch(ctx context.Context, t sandbox.Target, inst provider.Instance, fenceSeq uint64) error {
	if d.VerifyDispatch == nil {
		return nil
	}
	if err := d.VerifyDispatch(ctx, t, inst, fenceSeq); err != nil {
		return fmt.Errorf("%w: %w", ErrDispatchRejected, err)
	}
	return nil
}

func (d *Driver) dispatch(ctx context.Context, t sandbox.Target, inst provider.Instance, attemptID string, fenceSeq uint64, action func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.WithDispatch != nil {
		if attemptID == "" || fenceSeq == 0 || t.ID == "" || inst.TargetID != t.ID || t.TenantID == "" || inst.ProjectID == "" {
			return fmt.Errorf("%w: missing placement or attempt", ErrDispatchRejected)
		}
		return d.WithDispatch(ctx, t, inst, attemptID, fenceSeq, action)
	}
	if err := d.verifyDispatch(ctx, t, inst, fenceSeq); err != nil {
		return err
	}
	return action(ctx)
}

const callTimeout = 30 * time.Second

type dispatchKey struct{}

type dispatchAttempt struct {
	instance  provider.Instance
	attemptID string
	fenceSeq  uint64
}

func withDispatchAttempt(ctx context.Context, inst provider.Instance, attemptID string, fenceSeq uint64) context.Context {
	return context.WithValue(ctx, dispatchKey{}, dispatchAttempt{instance: inst, attemptID: attemptID, fenceSeq: fenceSeq})
}

func retryable(err error) bool {
	if err == nil || errors.Is(err, ErrDispatchRejected) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var api *apiError
	if errors.As(err, &api) {
		return api.Status == http.StatusRequestTimeout || api.Status == http.StatusTooManyRequests || api.Status >= 500 && api.Status < 600
	}
	var network net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, errMountBusy) || errors.As(err, &network) && network.Timeout()
}

func (d *Driver) retry(ctx context.Context, attempts int, call func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := call()
		attempts--
		if attempts == 0 || !retryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.retryInterval()):
		}
	}
}

func (d *Driver) do(ctx context.Context, t sandbox.Target, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if method == http.MethodGet {
		attempt, fenced := ctx.Value(dispatchKey{}).(dispatchAttempt)
		return d.retry(ctx, 4, func() error {
			if fenced {
				return d.dispatch(ctx, t, attempt.instance, attempt.attemptID, attempt.fenceSeq, func(ctx context.Context) error {
					return d.request(ctx, t, method, path, body, out)
				})
			}
			return d.request(ctx, t, method, path, body, out)
		})
	}
	return d.request(ctx, t, method, path, body, out)
}

func (d *Driver) request(ctx context.Context, t sandbox.Target, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Endpoint, "/")+"/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set(apiKeyHeader, t.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return fmt.Errorf("opensandbox: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		e.Message, e.Code = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.Code, t.APIKey)
		return e
	}
	if err != nil {
		return fmt.Errorf("opensandbox: read response body: %w", err)
	}
	if out != nil {
		if len(raw) == 0 {
			return fmt.Errorf("opensandbox: empty response body: %w", io.EOF)
		}
		return json.Unmarshal(raw, out)
	}
	return nil
}

func notFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	var page struct {
		Items *[]json.RawMessage `json:"items"`
	}
	err := d.do(ctx, t, http.MethodGet, "/sandboxes?pageSize=1", nil, &page)
	var e *apiError
	switch {
	case err == nil && page.Items != nil:
		return provider.SandboxCheck{Reachable: true, Authorized: true}
	case err == nil:
		return provider.SandboxCheck{Error: "unexpected response from sandbox endpoint"}
	case errors.Is(err, egress.ErrForbiddenDestination):
		return provider.SandboxCheck{Error: "destination address is not allowed"}
	case errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &e):
		return provider.SandboxCheck{Error: "unexpected response from sandbox endpoint"}
	}
	return provider.SandboxCheck{Error: "cannot reach sandbox endpoint"}
}

var validHandle = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func validPlacement(t sandbox.Target, inst provider.Instance) error {
	if inst.ID == "" || t.TenantID != "" && t.TenantID != inst.TenantID ||
		t.ID != "" && inst.TargetID != "" && t.ID != inst.TargetID {
		return errors.New("opensandbox: missing instance or conflicting target placement")
	}
	return nil
}

func (d *Driver) findOwned(ctx context.Context, t sandbox.Target, inst provider.Instance) (*sandboxInfo, error) {
	if err := validPlacement(t, inst); err != nil {
		return nil, err
	}
	var found *sandboxInfo
	for number := 1; number <= 1000; number++ {
		var page struct {
			Items      []sandboxInfo `json:"items"`
			Pagination struct {
				TotalPages  int  `json:"totalPages"`
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pagination"`
		}
		q := url.Values{"metadata": {metaInstance + "=" + inst.ID}, "pageSize": {"100"}, "page": {strconv.Itoa(number)}}
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		if page.Items == nil || page.Pagination.TotalPages < 0 {
			return nil, errors.New("opensandbox: incomplete sandbox list")
		}
		for i := range page.Items {
			s := &page.Items[i]
			if err := validateOwnership(s, inst); err != nil {
				return nil, err
			}
			if s.Status.State == "Terminated" {
				continue
			}
			if found != nil {
				return nil, fmt.Errorf("opensandbox: multiple active sandboxes for %s; refusing to change persistent data", inst.ID)
			}
			found = s
		}
		if !page.Pagination.HasNextPage && page.Pagination.TotalPages <= number {
			return found, nil
		}
	}
	return nil, errors.New("opensandbox: sandbox listing exceeded the safe pagination limit")
}

func validateOwnership(s *sandboxInfo, inst provider.Instance) error {
	if !validHandle.MatchString(s.ID) || s.Status.State == "" {
		return errors.New("opensandbox: invalid sandbox handle or missing state")
	}
	want := map[string]string{
		metaInstance: inst.ID, metaTenant: inst.TenantID, metaTarget: inst.TargetID, metaProject: inst.ProjectID,
	}
	for key, value := range want {
		if s.Metadata[key] != value {
			return fmt.Errorf("opensandbox: sandbox %s ownership mismatch for %s; refusing operation", s.ID, key)
		}
	}
	return nil
}

func (d *Driver) readOwned(ctx context.Context, t sandbox.Target, inst provider.Instance, id string) (*sandboxInfo, error) {
	if !validHandle.MatchString(id) {
		return nil, errors.New("opensandbox: invalid sandbox handle")
	}
	var s sandboxInfo
	if err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(id), nil, &s); err != nil {
		return nil, err
	}
	if s.ID != id {
		return nil, errors.New("opensandbox: sandbox handle changed")
	}
	if err := validateOwnership(&s, inst); err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *Driver) verifyState(ctx context.Context, t sandbox.Target, inst provider.Instance, expected *sandboxInfo) error {
	s, err := d.readOwned(ctx, t, inst, expected.ID)
	if err != nil {
		return err
	}
	if s.Status.State != expected.Status.State || s.Metadata[metaStorage] != expected.Metadata[metaStorage] {
		return fmt.Errorf("opensandbox: sandbox %s state or storage changed before dispatch", s.ID)
	}
	return nil
}

func (d *Driver) wait(ctx context.Context, t sandbox.Target, inst provider.Instance, initial *sandboxInfo, want string) error {
	pausing := initial.Status.State == "Pausing"
	resuming := initial.Status.State == "Resuming"
	for {
		s, err := d.readOwned(ctx, t, inst, initial.ID)
		if err != nil {
			return err
		}
		if initial.Metadata != nil && s.Metadata[metaStorage] != initial.Metadata[metaStorage] {
			return fmt.Errorf("opensandbox: sandbox %s changed storage while waiting", s.ID)
		}
		if s.Status.State == want {
			return nil
		}
		switch {
		case want == "Paused" && s.Status.State == "Pausing":
			pausing = true
		case want == "Paused" && s.Status.State == "Running":
			if pausing {
				return fmt.Errorf("opensandbox: pausing sandbox %s failed; the platform resumed it", s.ID)
			}
		case want == "Running" && (s.Status.State == "Pending" || s.Status.State == "Resuming"):
			resuming = true
		case want == "Running" && s.Status.State == "Paused" && initial.Status.State == "Paused" && !resuming:
		default:
			return fmt.Errorf("opensandbox: sandbox %s cannot reach %s from %s", s.ID, want, s.Status.State)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("opensandbox: waiting for %s to become %s: %w", s.ID, want, ctx.Err())
		case <-time.After(d.retryInterval()):
		}
	}
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	return d.ensure(ctx, t, r, "")
}

func (d *Driver) EnsureWithToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string) error {
	return d.ensure(ctx, t, r, token)
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token, expectedHandle string) error {
	if err := validPlacement(t, r.Instance); err != nil {
		return err
	}
	s, err := d.readOwned(ctx, t, r.Instance, expectedHandle)
	if err != nil {
		if notFound(err) {
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, expectedHandle)
		}
		return err
	}
	if s.Metadata[metaStorage] != storageFor(r.Instance) {
		return fmt.Errorf("opensandbox: sandbox %s storage ownership mismatch; refusing activation", s.ID)
	}
	switch s.Status.State {
	case "Running":
	case "Paused":
		if err := d.verifyState(ctx, t, r.Instance, s); err != nil {
			return err
		}
		if err := d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
			return d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/resume", nil, nil)
		}); err != nil {
			return err
		}
		if err := d.wait(ctx, t, r.Instance, s, "Running"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("opensandbox: sandbox %s is not running (state=%s)", expectedHandle, s.Status.State)
	}
	if err := d.verifyHandle(ctx, t, r.Instance, expectedHandle); err != nil {
		return err
	}
	if token != "" {
		if err := d.deliverToken(ctx, t, r, expectedHandle, token); err != nil {
			return err
		}
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(expectedHandle)
	}
	return nil
}

func (d *Driver) ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string) error {
	ctx = withDispatchAttempt(ctx, r.Instance, r.AttemptID, r.FenceSeq)
	if token == "" {
		token = r.Env[sandbox.TokenEnv]
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, token, expectedHandle)
	}
	s, err := d.findOwned(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	if s != nil {
		if s.Metadata[metaStorage] != storageFor(r.Instance) {
			return fmt.Errorf("opensandbox: sandbox %s storage ownership mismatch; refusing automatic recovery", s.ID)
		}
		switch s.Status.State {
		case "Running":
			if err := d.deliverToken(ctx, t, r, s.ID, token); err != nil {
				return err
			}
			if r.OnCreatedHandle != nil {
				r.OnCreatedHandle(s.ID)
			}
			return nil
		case "Paused", "Pausing":
			if s.Status.State == "Pausing" {
				if err := d.wait(ctx, t, r.Instance, s, "Paused"); err != nil {
					return err
				}
			}
			s.Status.State = "Paused"
			if err := d.verifyState(ctx, t, r.Instance, s); err != nil {
				return err
			}
			if err := d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
				return d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/resume", nil, nil)
			}); err != nil {
				return err
			}
			if err := d.wait(ctx, t, r.Instance, s, "Running"); err != nil {
				return err
			}
			if err := d.deliverToken(ctx, t, r, s.ID, token); err != nil {
				return err
			}
			if r.OnCreatedHandle != nil {
				r.OnCreatedHandle(s.ID)
			}
			return nil
		case "Pending", "Resuming":
			if err := d.wait(ctx, t, r.Instance, s, "Running"); err != nil {
				return err
			}
			if err := d.deliverToken(ctx, t, r, s.ID, token); err != nil {
				return err
			}
			if r.OnCreatedHandle != nil {
				r.OnCreatedHandle(s.ID)
			}
			return nil
		case "Failed":
			if s.Metadata[metaStorage] != retainedStorage {
				return fmt.Errorf("opensandbox: legacy sandbox %s may delete its data volumes; refusing automatic replacement; recover its data or rebuild from a verified snapshot", s.ID)
			}
			if err := d.deleteCompute(ctx, t, s, r.Instance, r.AttemptID, r.FenceSeq); err != nil {
				return err
			}
		default:
			return fmt.Errorf("opensandbox: sandbox %s is %s; refusing replacement until its state is safe", s.ID, s.Status.State)
		}
	}
	var created sandboxInfo
	if err := d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
		return d.do(ctx, t, http.MethodPost, "/sandboxes", d.createRequest(t, r), &created)
	}); err != nil {
		return err
	}
	if !validHandle.MatchString(created.ID) {
		return errors.New("opensandbox: create returned an invalid sandbox handle")
	}
	if created.Metadata != nil {
		if err := validateOwnership(&created, r.Instance); err != nil {
			return err
		}
		if created.Metadata[metaStorage] != storageFor(r.Instance) {
			return errors.New("opensandbox: create returned conflicting storage ownership")
		}
	}
	switch created.Status.State {
	case "Running":
	case "Pending", "Resuming":
		if err := d.wait(ctx, t, r.Instance, &created, "Running"); err != nil {
			return err
		}
	default:
		return errors.New("opensandbox: unexpected state in create response")
	}
	if err := d.deliverToken(ctx, t, r, created.ID, token); err != nil {
		return err
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(created.ID)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if d.WithDispatch != nil {
		return fmt.Errorf("%w: token delivery requires EnsureWithToken", ErrDispatchRejected)
	}
	if err := d.verifyDispatch(ctx, t, inst, 0); err != nil {
		return fmt.Errorf("opensandbox: dispatch is no longer current: %w", err)
	}
	s, err := d.findOwned(ctx, t, inst)
	if err != nil {
		return err
	}
	if s == nil || s.Status.State != "Running" {
		return sandbox.ErrNoRunningSandbox
	}
	return d.deliverToken(ctx, t, provider.EnsureRequest{Instance: inst}, s.ID, token)
}

var (
	errMountBusy          = errors.New("opensandbox: mount setup in progress")
	errTokenTargetSymlink = errors.New("bootstrap token target contains a symlink")
)

func (d *Driver) retryInterval() time.Duration {
	if d.PollInterval > 0 {
		return d.PollInterval
	}
	return time.Second
}

func storageFor(inst provider.Instance) string {
	if inst.IsEphemeral() {
		return ephemeralStorage
	}
	return retainedStorage
}

func (d *Driver) verifyHandle(ctx context.Context, t sandbox.Target, inst provider.Instance, id string) error {
	current, err := d.readOwned(ctx, t, inst, id)
	if err != nil {
		return err
	}
	if current.Metadata[metaStorage] != storageFor(inst) {
		return fmt.Errorf("opensandbox: sandbox %s storage ownership mismatch", id)
	}
	if current.Status.State != "Running" {
		return fmt.Errorf("%w: sandbox %s is not running", sandbox.ErrNoRunningSandbox, id)
	}
	return nil
}

func (d *Driver) proxy(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, id, path, contentType string, payload []byte) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := d.verifyHandle(ctx, t, r.Instance, id); err != nil {
		return fmt.Errorf("opensandbox: sandbox handle is no longer current: %w", err)
	}
	port := d.ExecdPort
	if port == 0 {
		port = 44772
	}
	u := fmt.Sprintf("%s/v1/sandboxes/%s/proxy/%d/%s", strings.TrimRight(t.Endpoint, "/"), url.PathEscape(id), port, path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set(apiKeyHeader, t.APIKey)
	req.Header.Set("Content-Type", contentType)
	return d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
		resp, err := d.client().Do(req.WithContext(ctx))
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 {
			return &apiError{Status: resp.StatusCode}
		}
		if path == "command" {
			return parseExecdCommandStream(resp, t.APIKey)
		}
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return err
	})
}

func parseExecdCommandStream(resp *http.Response, apiKey string) error {
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	sc.Buffer(make([]byte, 4096), 256<<10)
	completed := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if line == "" {
			continue
		}
		var ev struct {
			Type     string `json:"type"`
			ExitCode *int   `json:"exit_code"`
			Code     string `json:"code"`
			Message  string `json:"message"`
			Error    *struct {
				EName   string `json:"ename"`
				EValue  string `json:"evalue"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if (ev.Type == "error" || ev.Type == "execution_complete") && ev.ExitCode != nil && *ev.ExitCode == 75 {
			return errMountBusy
		}
		switch ev.Type {
		case "error":
			msg := strings.TrimSpace(ev.Code + " " + ev.Message)
			if ev.Error != nil {
				msg = strings.TrimSpace(msg + " " + ev.Error.EName + " " + ev.Error.EValue + " " + ev.Error.Message)
			}
			if ev.ExitCode != nil && *ev.ExitCode == 2 {
				return fmt.Errorf("%w: %s", errTokenTargetSymlink, sandbox.Redact(msg, apiKey))
			}
			return fmt.Errorf("execd command error: %s", sandbox.Redact(msg, apiKey))
		case "execution_complete":
			if ev.ExitCode == nil {
				return errors.New("execd did not confirm the mount check exit code")
			}
			completed = true
			if *ev.ExitCode != 0 {
				if *ev.ExitCode == 2 {
					return fmt.Errorf("%w (exit code %d)", errTokenTargetSymlink, *ev.ExitCode)
				}
				return fmt.Errorf("exit code %d", *ev.ExitCode)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !completed {
		return fmt.Errorf("execd command stream ended without execution_complete: %w", io.ErrUnexpectedEOF)
	}
	return nil
}

func (d *Driver) deliverToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, id, token string) error {
	command, err := json.Marshal(map[string]string{"command": verifyTokenMountScript})
	if err != nil {
		return err
	}
	var body []byte
	var contentType string
	if token != "" {
		body, contentType, err = tokenUpload(token)
		if err != nil {
			return err
		}
	}
	return d.retry(ctx, 10, func() error {
		if err := d.proxy(ctx, t, r, id, "command", "application/json", command); err != nil {
			return fmt.Errorf("opensandbox: verify bootstrap token target on %s: %w", id, err)
		}
		if token != "" {
			if err := d.proxy(ctx, t, r, id, "files/upload", contentType, body); err != nil {
				return fmt.Errorf("opensandbox: deliver the bootstrap token to %s: %w", id, err)
			}
		}
		return nil
	})
}

func tokenUpload(token string) ([]byte, string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	meta, _ := json.Marshal(map[string]any{"path": sandbox.TokenFile, "owner": "og-runtime", "group": "og-runtime", "mode": 600})
	part, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="metadata"; filename="metadata.json"`}, "Content-Type": {"application/json"},
	})
	if err == nil {
		_, _ = part.Write(meta)
		part, err = mw.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="bootstrap-token"`}, "Content-Type": {"application/octet-stream"},
		})
	}
	if err != nil {
		return nil, "", err
	}
	_, _ = part.Write([]byte(token))
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), mw.FormDataContentType(), nil
}

func VolumeName(instanceID string, generation int32, name string) string {
	vol := strings.ToLower(strings.TrimPrefix(instanceID, "ins_"))
	if generation > 0 {
		return "og-" + vol + "-g" + strconv.FormatInt(int64(generation), 10) + "-" + name
	}
	return "og-" + vol + "-" + name
}

// external: OpenSandbox gVisor runtime rejects network policies.
func (d *Driver) createRequest(t sandbox.Target, r provider.EnsureRequest) map[string]any {
	ephemeral := r.Instance.IsEphemeral()
	storageTag := storageFor(r.Instance)
	volume := func(name, path string) map[string]any {
		return map[string]any{
			"name": name, "mountPath": path,
			"pvc": map[string]any{
				"claimName":                  VolumeName(r.Instance.ID, r.DataGeneration, name),
				"createIfNotExists":          r.AllowCreateData || ephemeral,
				"deleteOnSandboxTermination": ephemeral,
			},
		}
	}
	var egress []map[string]any
	for _, a := range sandbox.PlatformAddrs(r.Env, d.Allow) {
		host, port, err := net.SplitHostPort(a)
		n, perr := strconv.Atoi(port)
		if err != nil || perr != nil {
			continue
		}
		egress = append(egress, map[string]any{"action": "allow", "target": host, "ports": []int{n}})
	}
	entry := defaultEntrypoint
	if len(d.Entrypoint) > 0 {
		entry = append([]string{"sh", "-c", prepareDirectoriesScript + `exec "$@"`, "opengent"}, d.Entrypoint...)
	}
	image := map[string]any{"uri": r.Image}
	if r.RegistryAuth.Robot() {
		image["auth"] = map[string]any{"username": r.RegistryAuth.Username, "password": r.RegistryAuth.Password}
	}
	env := maps.Clone(r.Env)
	delete(env, sandbox.TokenEnv)
	req := map[string]any{
		"image":      image,
		"entrypoint": entry,
		"env":        env,
		"resourceLimits": map[string]any{
			"cpu": strconv.FormatInt(r.Resources.CPUMillis, 10) + "m", "memory": strconv.FormatInt(r.Resources.MemoryBytes>>20, 10) + "Mi",
		},
		"metadata": map[string]string{metaInstance: r.Instance.ID, metaTenant: r.Instance.TenantID, metaProject: r.Instance.ProjectID, metaTarget: r.Instance.TargetID, metaStorage: storageTag},
		"volumes":  []any{volume("home", "/home/agent"), volume("workspace", "/workspace")},
	}
	if !t.ClusterEgress {
		req["networkPolicy"] = map[string]any{"defaultAction": "deny", "egress": egress}
	}
	return req
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = strings.Join([]string{
			t.TenantID, t.ID, r.Instance.TenantID, r.Instance.ProjectID, r.Instance.TargetID,
			r.Instance.ID, r.AttemptID, strconv.FormatUint(r.FenceSeq, 10),
		}, "\x00")
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

var ErrSandboxMissing = errors.New("opensandbox: the instance's sandbox was not found")

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	ctx = withDispatchAttempt(ctx, r.Instance, r.AttemptID, r.FenceSeq)
	var (
		s   *sandboxInfo
		err error
	)
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		if verr := validPlacement(t, r.Instance); verr != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, verr)
		}
		s, err = d.readOwned(ctx, t, r.Instance, handle)
		if notFound(err) {
			s, err = nil, nil
		}
	} else {
		s, err = d.findOwned(ctx, t, r.Instance)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
	}
	if err := d.verifyDispatch(ctx, t, r.Instance, r.FenceSeq); err != nil {
		return fmt.Errorf("%w: opensandbox dispatch is no longer current: %w", provider.ErrStopNotDispatched, err)
	}
	switch s.Status.State {
	case "Paused":
		return nil
	case "Pausing":
		if err := d.wait(ctx, t, r.Instance, s, "Paused"); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return nil
	case "Running":
	default:
		return fmt.Errorf("%w: cannot pause sandbox in state %s", provider.ErrStopNotDispatched, s.Status.State)
	}
	if err := d.verifyState(ctx, t, r.Instance, s); err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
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
	if err := d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
		return d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil)
	}); err != nil {
		var ae *apiError
		if errors.Is(err, ErrDispatchRejected) || errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests && ae.Status != http.StatusConflict {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	return d.wait(ctx, t, r.Instance, s, "Paused")
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.findOwned(ctx, t, inst)
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.Status.State {
	case "Paused":
		return true, true, nil
	case "Running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (d *Driver) deleteCompute(ctx context.Context, t sandbox.Target, s *sandboxInfo, inst provider.Instance, attemptID string, fenceSeq uint64) error {
	switch s.Status.State {
	case "Running", "Paused", "Failed":
	default:
		return fmt.Errorf("opensandbox: cannot delete sandbox in state %s", s.Status.State)
	}
	if err := d.verifyState(ctx, t, inst, s); err != nil {
		return err
	}
	if err := d.dispatch(ctx, t, inst, attemptID, fenceSeq, func(ctx context.Context) error {
		return d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.ID), nil, nil)
	}); err != nil && !notFound(err) {
		return err
	}
	for {
		current, err := d.readOwned(ctx, t, inst, s.ID)
		if notFound(err) || err == nil && current.Status.State == "Terminated" {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.retryInterval()):
		}
	}
}

func (d *Driver) pauseKnown(ctx context.Context, t sandbox.Target, r provider.DeleteRequest, s *sandboxInfo) error {
	switch s.Status.State {
	case "Paused", "Failed":
		return nil
	case "Pausing":
		return d.wait(ctx, t, r.Instance, s, "Paused")
	case "Running":
	default:
		return fmt.Errorf("opensandbox: cannot pause sandbox in state %s", s.Status.State)
	}
	if err := d.verifyState(ctx, t, r.Instance, s); err != nil {
		return err
	}
	err := d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
		return d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil)
	})
	if err != nil {
		if notFound(err) {
			cur, getErr := d.readOwned(ctx, t, r.Instance, s.ID)
			if notFound(getErr) || getErr == nil && cur.Status.State == "Terminated" {
				return nil
			}
		}
		return err
	}
	return d.wait(ctx, t, r.Instance, s, "Paused")
}

func (d *Driver) deleteByHandle(ctx context.Context, t sandbox.Target, r provider.DeleteRequest, handle string) error {
	if err := validPlacement(t, r.Instance); err != nil {
		return err
	}
	s, err := d.readOwned(ctx, t, r.Instance, handle)
	if notFound(err) || (err == nil && s.Status.State == "Terminated") {
		if r.Instance.IsEphemeral() && !r.Rebuild && !r.KeepData {
			absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, handle)
			if verr != nil {
				return fmt.Errorf("%w: %w", ErrDataCleanupRequired, verr)
			}
			if !absent {
				return fmt.Errorf("%w: ephemeral sandbox or volume still present for %s", ErrDataCleanupRequired, r.Instance.ID)
			}
			return nil
		}
		if !r.Rebuild && !r.KeepData {
			return ErrDataCleanupRequired
		}
		return nil
	}
	if err != nil {
		return err
	}
	if r.KeepData {
		if s.Metadata[metaStorage] != retainedStorage {
			return fmt.Errorf("%w: legacy sandbox %s may delete its volumes with it", provider.ErrDataNotProtected, s.ID)
		}
	} else {
		if s.Metadata[metaStorage] != storageFor(r.Instance) {
			return fmt.Errorf("%w: sandbox %s storage ownership mismatch", ErrDataCleanupRequired, s.ID)
		}
		if !r.Rebuild && s.Metadata[metaStorage] == retainedStorage {
			if s.Status.State != "Deleting" && s.Status.State != "Terminating" {
				if err := d.pauseKnown(ctx, t, r, s); err != nil {
					return err
				}
			}
			return ErrDataCleanupRequired
		}
	}
	if s.Status.State == "Deleting" || s.Status.State == "Terminating" {
		if r.Instance.IsEphemeral() && !r.Rebuild && !r.KeepData {
			return fmt.Errorf("%w: ephemeral sandbox %s is still %s", ErrDataCleanupRequired, s.ID, s.Status.State)
		}
		return nil
	}
	switch s.Status.State {
	case "Running", "Paused", "Failed":
	default:
		return fmt.Errorf("opensandbox: cannot delete sandbox in state %s", s.Status.State)
	}
	if r.Instance.IsEphemeral() && !r.Rebuild && !r.KeepData {
		if err := d.deleteCompute(ctx, t, s, r.Instance, r.AttemptID, r.FenceSeq); err != nil {
			return err
		}
		absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, s.ID)
		if verr != nil {
			return fmt.Errorf("%w: %w", ErrDataCleanupRequired, verr)
		}
		if !absent {
			return fmt.Errorf("%w: ephemeral sandbox or volume still present for %s", ErrDataCleanupRequired, r.Instance.ID)
		}
		return nil
	}
	if err := d.verifyState(ctx, t, r.Instance, s); err != nil {
		return err
	}
	if err := d.dispatch(ctx, t, r.Instance, r.AttemptID, r.FenceSeq, func(ctx context.Context) error {
		return d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.ID), nil, nil)
	}); err != nil && !notFound(err) {
		return err
	}
	return nil
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	ctx = withDispatchAttempt(ctx, r.Instance, r.AttemptID, r.FenceSeq)
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		return d.deleteByHandle(ctx, t, r, handle)
	}
	s, err := d.findOwned(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	if s != nil && r.OnDiscoveredHandle != nil {
		r.OnDiscoveredHandle(s.ID)
		return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, s.ID)
	}
	if r.Instance.IsEphemeral() && !r.Rebuild && !r.KeepData {
		handle := ""
		if s != nil {
			if s.Metadata[metaStorage] != ephemeralStorage {
				return fmt.Errorf("%w: sandbox %s does not carry %s=%s", ErrDataCleanupRequired, s.ID, metaStorage, ephemeralStorage)
			}
			handle = s.ID
			if err := d.deleteCompute(ctx, t, s, r.Instance, r.AttemptID, r.FenceSeq); err != nil {
				return err
			}
		}
		absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, handle)
		if verr != nil {
			return fmt.Errorf("%w: %w", ErrDataCleanupRequired, verr)
		}
		if !absent {
			return fmt.Errorf("%w: ephemeral sandbox or volume still present for %s", ErrDataCleanupRequired, r.Instance.ID)
		}
		return nil
	}
	if r.KeepData {
		if s == nil {
			return nil
		}
		if s.Metadata[metaStorage] != retainedStorage {
			return fmt.Errorf("%w: legacy sandbox %s may delete its volumes with it", provider.ErrDataNotProtected, s.ID)
		}
		return d.deleteCompute(ctx, t, s, r.Instance, r.AttemptID, r.FenceSeq)
	}
	if s != nil {
		if s.Metadata[metaStorage] != storageFor(r.Instance) {
			return fmt.Errorf("%w: sandbox %s storage ownership mismatch", ErrDataCleanupRequired, s.ID)
		}
		if !r.Rebuild && s.Metadata[metaStorage] == retainedStorage {
			if err := d.pauseKnown(ctx, t, r, s); err != nil {
				return err
			}
			return ErrDataCleanupRequired
		}
		if err := d.deleteCompute(ctx, t, s, r.Instance, r.AttemptID, r.FenceSeq); err != nil {
			return err
		}
	}
	if !r.Rebuild {
		return ErrDataCleanupRequired
	}
	return nil
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if err := validPlacement(t, inst); err != nil {
		return false, err
	}
	if providerHandle != "" {
		s, err := d.readOwned(ctx, t, inst, providerHandle)
		if err == nil && s.Status.State != "Terminated" {
			return false, nil
		}
		if err != nil && !notFound(err) {
			return false, err
		}
	}
	current, err := d.findOwned(ctx, t, inst)
	return current == nil && err == nil, err
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	s, err := d.findOwned(ctx, t, inst)
	if err != nil || s == nil {
		return "", false, err
	}
	return s.ID, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	if err := validPlacement(t, inst); err != nil {
		return sandbox.HandleStateUnknown, err
	}
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New("opensandbox: provider handle is required to inspect state")
	}
	s, err := d.readOwned(ctx, t, inst, handle)
	if notFound(err) {
		return sandbox.HandleStateAbsent, nil
	}
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	switch s.Status.State {
	case "Running":
		return sandbox.HandleStateRunning, nil
	case "Paused":
		return sandbox.HandleStateStopped, nil
	case "Terminated":
		return sandbox.HandleStateAbsent, nil
	case "Pending", "Resuming", "Pausing", "Deleting", "Terminating":
		return sandbox.HandleStateTransitioning, nil
	case "Failed":
		return sandbox.HandleStateFailed, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}
