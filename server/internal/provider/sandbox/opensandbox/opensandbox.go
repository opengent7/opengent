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
	metaStorage      = "opengent.storage"
	retainedStorage  = "retained-v1"
	ephemeralStorage = "ephemeral-v1"
)

// external: OpenSandbox 1.1.1 has no public volume-delete API.
var ErrDataCleanupRequired = errors.New("opensandbox: DATA_CLEANUP_REQUIRED: persistent volumes are retained; verified backend volume cleanup is required")

const checkTmpfsMountShellFn = `check_tmpfs_mount() {
  dir="$1"
  mounts_file="${OPENGENT_PROC_MOUNTS:-/proc/mounts}"
  awk -v dir="$dir" '
    $2 == dir { fs=$3; opts=$4; found=1 }
    index($2, dir "/") == 1 {
      sub_fs[$2] = $3
    }
    END {
      if (!found || fs != "tmpfs") exit 1
      for (mp in sub_fs) {
        if (sub_fs[mp] != "tmpfs") exit 1
      }
      n = split(opts, a, ",")
      nosuid=0; nodev=0; noexec=0; size_ok=0
      for (i = 1; i <= n; i++) {
        if (a[i] == "nosuid") nosuid=1
        else if (a[i] == "nodev") nodev=1
        else if (a[i] == "noexec") noexec=1
        else if (a[i] ~ /^size=[0-9]+[kKmMgG]?$/) {
          val = substr(a[i], 6)
          unit = substr(val, length(val), 1)
          if (unit ~ /[kKmMgG]/) {
            num = substr(val, 1, length(val) - 1) + 0
            if (unit == "k" || unit == "K") bytes = num * 1024
            else if (unit == "m" || unit == "M") bytes = num * 1024 * 1024
            else if (unit == "g" || unit == "G") bytes = num * 1024 * 1024 * 1024
          } else {
            bytes = val + 0
          }
          if (bytes > 0 && bytes <= 16777216) size_ok=1
        }
      }
      if (!nosuid || !nodev || !noexec || !size_ok) exit 1
    }
  ' "$mounts_file"
}`

// external: OpenSandbox requires an explicit entrypoint on create so it can prepend execd.
const openSandboxBootstrapScript = `set -eu
` + checkTmpfsMountShellFn + `
mount_tmpfs() {
  dir="$1"
  opts="$2"
  uid="$3"
  gid="$4"
  mode="$5"
  for p in /var /var/lib /run /run/opengent "$dir"; do
    [ ! -L "$p" ] || { echo "symlink forbidden: $p" >&2; exit 2; }
  done
  mkdir -p "$dir"
  [ ! -L "$dir" ] || { echo "symlink forbidden: $dir" >&2; exit 2; }
  if ! awk -v dir="$dir" '$2 == dir { found=1 } END { exit(found ? 0 : 1) }' /proc/mounts; then
    mount -t tmpfs -o "$opts" og-tmpfs "$dir"
  fi
  check_tmpfs_mount "$dir" || { echo "invalid tmpfs mount: $dir" >&2; exit 3; }
  chown "$uid:$gid" "$dir"
  chmod "$mode" "$dir"
}
mount_tmpfs /var/lib/opengent-runtime mode=0700,uid=10002,gid=10002,size=16m,nosuid,nodev,noexec 10002 10002 0700
mount_tmpfs /run/opengent/secrets mode=0750,uid=10002,gid=10001,size=16m,nosuid,nodev,noexec 10002 10001 0750
mount_tmpfs /run/opengent/t3-ephemeral mode=0750,uid=10002,gid=10001,size=16m,nosuid,nodev,noexec 10002 10001 0750
exec tini -- /opt/opengent/runtime/og-init`

var defaultEntrypoint = []string{"sh", "-c", openSandboxBootstrapScript}

type Driver struct {
	Allow        []string
	HTTP         *http.Client
	PollInterval time.Duration
	Entrypoint   []string
	ExecdPort    int

	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver                   = (*Driver)(nil)
	_ sandbox.DescriptorProvider       = (*Driver)(nil)
	_ sandbox.DataKeeper               = (*Driver)(nil)
	_ sandbox.TokenDeliverer           = (*Driver)(nil)
	_ sandbox.StopStateInspector       = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier = (*Driver)(nil)
)

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverOpenSandbox)
	return desc
}

func (d *Driver) KeepsData() bool { return true }

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: true, Ephemeral: false, Fork: true,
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
	Status  int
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

const callTimeout = 30 * time.Second

func (d *Driver) do(ctx context.Context, t sandbox.Target, method, path string, body, out any) error {
	if method != http.MethodPost || path != "/sandboxes" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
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
	if err != nil {
		return fmt.Errorf("opensandbox: read response body: %w", err)
	}
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		e.Message, e.Code = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.Code, t.APIKey)
		return e
	}
	if out != nil {
		if len(raw) == 0 {
			return errors.New("opensandbox: empty response body")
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

func (d *Driver) find(ctx context.Context, t sandbox.Target, instanceID string) (*sandboxInfo, error) {
	var found *sandboxInfo
	for number := 1; number <= 1000; number++ {
		var page struct {
			Items      []sandboxInfo `json:"items"`
			Pagination struct {
				TotalPages  int  `json:"totalPages"`
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pagination"`
		}
		q := url.Values{"metadata": {metaInstance + "=" + instanceID}, "pageSize": {"100"}, "page": {strconv.Itoa(number)}}
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for i := range page.Items {
			s := &page.Items[i]
			if s.Status.State == "Terminated" {
				continue
			}
			if found != nil {
				return nil, fmt.Errorf("opensandbox: multiple active sandboxes for %s; refusing to change persistent data", instanceID)
			}
			found = s
		}
		if !page.Pagination.HasNextPage && page.Pagination.TotalPages <= number {
			return found, nil
		}
	}
	return nil, errors.New("opensandbox: sandbox listing exceeded the safe pagination limit")
}

func (d *Driver) wait(ctx context.Context, t sandbox.Target, id, want string) error {
	interval := d.PollInterval
	if interval <= 0 {
		interval = time.Second
	}
	pausing := false
	for {
		var s sandboxInfo
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(id), nil, &s); err != nil {
			return err
		}
		switch s.Status.State {
		case want:
			return nil
		case "Failed", "Terminated":
			return fmt.Errorf("opensandbox: sandbox %s is %s: %s %s", id, s.Status.State, s.Status.Reason, s.Status.Message)
		case "Pausing":
			pausing = true
		case "Running":
			if want == "Paused" && pausing {
				return fmt.Errorf("opensandbox: pausing sandbox %s failed; the platform resumed it", id)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("opensandbox: waiting for %s to become %s: %w", id, want, ctx.Err())
		case <-time.After(interval):
		}
	}
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	token := r.Env[sandbox.TokenEnv]
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	if s != nil {
		switch s.Status.State {
		case "Running":
			return d.deliverToken(ctx, t, s.ID, token)
		case "Paused", "Pausing":
			if s.Status.State == "Pausing" {
				if err := d.wait(ctx, t, s.ID, "Paused"); err != nil {
					return err
				}
			}
			if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/resume", nil, nil); err != nil {
				return err
			}
			if err := d.wait(ctx, t, s.ID, "Running"); err != nil {
				return err
			}
			return d.deliverToken(ctx, t, s.ID, token)
		case "Pending", "Resuming":
			if err := d.wait(ctx, t, s.ID, "Running"); err != nil {
				return err
			}
			return d.deliverToken(ctx, t, s.ID, token)
		case "Failed":
			if s.Metadata[metaStorage] != retainedStorage {
				return fmt.Errorf("opensandbox: legacy sandbox %s may delete its data volumes; refusing automatic replacement; recover its data or rebuild from a verified snapshot", s.ID)
			}
			if err := d.deleteCompute(ctx, t, s.ID); err != nil {
				return err
			}
		default:
			return fmt.Errorf("opensandbox: sandbox %s is %s; refusing replacement until its state is safe", s.ID, s.Status.State)
		}
	}
	var created sandboxInfo
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes", d.createRequest(t, r), &created); err != nil {
		return err
	}
	if created.Status.State != "Running" {
		if err := d.wait(ctx, t, created.ID, "Running"); err != nil {
			return err
		}
	}
	return d.deliverToken(ctx, t, created.ID, token)
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if token == "" {
		return nil
	}
	s, err := d.find(ctx, t, inst.ID)
	if err != nil {
		return err
	}
	if s == nil || s.Status.State != "Running" {
		return sandbox.ErrNoRunningSandbox
	}
	return d.deliverToken(ctx, t, s.ID, token)
}

const verifyTokenMountScript = `set -eu
` + checkTmpfsMountShellFn + `
ensure_tmpfs() {
  dir="$1"
  opts="$2"
  uid="$3"
  gid="$4"
  mode="$5"
  for p in /var /var/lib /run /run/opengent "$dir"; do
    [ ! -L "$p" ] || { echo "symlink forbidden: $p" >&2; exit 2; }
  done
  if ! awk -v dir="$dir" '$2 == dir { found=1 } END { exit(found ? 0 : 1) }' /proc/mounts; then
    mkdir -p "$dir" && [ ! -L "$dir" ] && mount -t tmpfs -o "$opts" og-tmpfs "$dir" || { echo "failed to mount tmpfs: $dir" >&2; exit 3; }
  fi
  check_tmpfs_mount "$dir" || { echo "invalid tmpfs mount: $dir" >&2; exit 3; }
  chown "$uid:$gid" "$dir" || exit 4
  chmod "$mode" "$dir" || exit 4
}
d=/var/lib/opengent-runtime
id="$d/identity"
f="` + sandbox.TokenFile + `"
for p in /var /var/lib "$d" "$id" "$f"; do
  [ ! -L "$p" ] || { echo "symlink forbidden: $p" >&2; exit 2; }
done
ensure_tmpfs /var/lib/opengent-runtime mode=0700,uid=10002,gid=10002,size=16m,nosuid,nodev,noexec 10002 10002 0700
ensure_tmpfs /run/opengent/secrets mode=0750,uid=10002,gid=10001,size=16m,nosuid,nodev,noexec 10002 10001 0750
ensure_tmpfs /run/opengent/t3-ephemeral mode=0750,uid=10002,gid=10001,size=16m,nosuid,nodev,noexec 10002 10001 0750
install -d -m 0700 -o og-runtime -g og-runtime "$id" || exit 4
for p in /var /var/lib "$d" "$id" "$f" /run /run/opengent /run/opengent/secrets /run/opengent/t3-ephemeral; do
  [ ! -L "$p" ] || { echo "symlink forbidden: $p" >&2; exit 2; }
done`

var errTokenTargetSymlink = errors.New("bootstrap token target contains a symlink")

func (d *Driver) retryInterval() time.Duration {
	if d.PollInterval > 0 {
		return d.PollInterval
	}
	return time.Second
}

func (d *Driver) verifyTokenMount(ctx context.Context, t sandbox.Target, id string, port int) error {
	payload, err := json.Marshal(map[string]any{"command": verifyTokenMountScript})
	if err != nil {
		return err
	}
	u := fmt.Sprintf("%s/v1/sandboxes/%s/proxy/%d/command", strings.TrimRight(t.Endpoint, "/"), url.PathEscape(id), port)
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set(apiKeyHeader, t.APIKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := d.client().Do(req)
		if err == nil {
			err = parseExecdCommandStream(resp, t.APIKey)
			_ = resp.Body.Close()
			if err == nil {
				return nil
			}
			if errors.Is(err, errTokenTargetSymlink) {
				return fmt.Errorf("opensandbox: verify bootstrap token target on %s: %w", id, err)
			}
		}
		if attempt >= 9 {
			return fmt.Errorf("opensandbox: verify bootstrap token target on %s: %w", id, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("opensandbox: verify bootstrap token target on %s: %w", id, ctx.Err())
		case <-time.After(d.retryInterval()):
		}
	}
}

func parseExecdCommandStream(resp *http.Response, apiKey string) error {
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d %s", resp.StatusCode, sandbox.Redact(strings.TrimSpace(string(raw)), apiKey))
	}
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
			completed = true
			if ev.ExitCode != nil && *ev.ExitCode != 0 {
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
		return errors.New("execd command stream ended without execution_complete")
	}
	return nil
}

func (d *Driver) deliverToken(ctx context.Context, t sandbox.Target, id, token string) error {
	if token == "" {
		return nil
	}
	port := d.ExecdPort
	if port == 0 {
		port = 44772
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := d.verifyTokenMount(ctx, t, id, port); err != nil {
		return err
	}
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
		return err
	}
	_, _ = part.Write([]byte(token))
	if err := mw.Close(); err != nil {
		return err
	}
	u := fmt.Sprintf("%s/v1/sandboxes/%s/proxy/%d/files/upload", strings.TrimRight(t.Endpoint, "/"), url.PathEscape(id), port)
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body.Bytes()))
		if err != nil {
			return err
		}
		req.Header.Set(apiKeyHeader, t.APIKey)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := d.client().Do(req)
		if err == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode < 300 {
				return nil
			}
			err = fmt.Errorf("HTTP %d %s", resp.StatusCode, sandbox.Redact(strings.TrimSpace(string(raw)), token, t.APIKey))
		}
		if attempt >= 9 {
			return fmt.Errorf("opensandbox: deliver the bootstrap token to %s: %w", id, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("opensandbox: deliver the bootstrap token to %s: %w", id, ctx.Err())
		case <-time.After(d.retryInterval()):
		}
	}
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
	storageTag := retainedStorage
	if ephemeral {
		storageTag = ephemeralStorage
	}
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
	entry := d.Entrypoint
	if len(entry) == 0 {
		entry = defaultEntrypoint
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
		"metadata": map[string]string{metaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID, metaStorage: storageTag},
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
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

var ErrSandboxMissing = errors.New("opensandbox: the instance's sandbox was not found")

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
	}
	switch s.Status.State {
	case "Paused":
		return nil
	case "Pausing":
		if err := d.wait(ctx, t, s.ID, "Paused"); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return nil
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
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests && ae.Status != http.StatusConflict {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	return d.wait(ctx, t, s.ID, "Paused")
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.find(ctx, t, inst.ID)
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

func (d *Driver) deleteCompute(ctx context.Context, t sandbox.Target, id string) error {
	if err := d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(id), nil, nil); err != nil && !notFound(err) {
		return err
	}
	interval := d.PollInterval
	if interval <= 0 {
		interval = time.Second
	}
	for {
		var s sandboxInfo
		err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(id), nil, &s)
		if notFound(err) || (err == nil && s.Status.State == "Terminated") {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func (d *Driver) pauseKnown(ctx context.Context, t sandbox.Target, s *sandboxInfo) error {
	switch s.Status.State {
	case "Paused", "Terminated", "Failed":
		return nil
	case "Pausing":
		return d.wait(ctx, t, s.ID, "Paused")
	}
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil); err != nil {
		if notFound(err) {
			var cur sandboxInfo
			if gerr := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(s.ID), nil, &cur); notFound(gerr) || (gerr == nil && cur.Status.State == "Terminated") {
				return nil
			}
		}
		return err
	}
	return d.wait(ctx, t, s.ID, "Paused")
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	if r.Instance.IsEphemeral() && !r.Rebuild && !r.KeepData {
		handle := ""
		if s != nil {
			if s.Metadata[metaStorage] != ephemeralStorage {
				return fmt.Errorf("%w: sandbox %s does not carry %s=%s", ErrDataCleanupRequired, s.ID, metaStorage, ephemeralStorage)
			}
			handle = s.ID
			if err := d.deleteCompute(ctx, t, s.ID); err != nil {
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
		return d.deleteCompute(ctx, t, s.ID)
	}
	if s != nil {
		if !r.Rebuild && s.Metadata[metaStorage] == retainedStorage {
			if err := d.pauseKnown(ctx, t, s); err != nil {
				return err
			}
			return ErrDataCleanupRequired
		}
		if err := d.deleteCompute(ctx, t, s.ID); err != nil {
			return err
		}
	}
	if !r.Rebuild {
		return ErrDataCleanupRequired
	}
	return nil
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if providerHandle != "" {
		var s sandboxInfo
		err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(providerHandle), nil, &s)
		if err == nil && s.Status.State != "Terminated" {
			return false, nil
		}
		if err != nil && !notFound(err) {
			return false, err
		}
	}
	for number := 1; number <= 1000; number++ {
		var page struct {
			Items      []sandboxInfo `json:"items"`
			Pagination struct {
				TotalPages  int  `json:"totalPages"`
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pagination"`
		}
		q := url.Values{"metadata": {metaStorage + "=" + ephemeralStorage}, "pageSize": {"100"}, "page": {strconv.Itoa(number)}}
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes?"+q.Encode(), nil, &page); err != nil {
			return false, err
		}
		for i := range page.Items {
			s := &page.Items[i]
			if s.Status.State == "Terminated" {
				continue
			}
			if s.Metadata[metaInstance] == inst.ID {
				return false, nil
			}
		}
		if !page.Pagination.HasNextPage && page.Pagination.TotalPages <= number {
			return true, nil
		}
	}
	return false, errors.New("opensandbox: ephemeral absence verification exceeded safe pagination limit")
}
