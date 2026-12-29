package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

const (
	serviceAccountTokenPrefix = "ogsa_"
	personalTokenPrefix       = "ogt_"
	defaultWaitTimeout        = 5 * time.Minute
	defaultWaitInterval       = 2 * time.Second
	defaultMaxPages           = 50
)

type callOptions struct {
	Tenant         string
	TokenFile      string
	Params         []string
	Data           string
	UploadFile     string
	OutFile        string
	IdempotencyKey string
	AllPages       bool
	MaxPages       int
	Wait           bool
	WaitTimeout    time.Duration
	WaitInterval   time.Duration
	DryRun         bool
	Yes            bool
	Compact        bool
}

type authContext struct {
	Plane     opsPlane
	Token     string
	Tenant    string
	TokenKind string
}

func readTokenFromFile(path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // CLI 显式读取用户指定的凭据文件
	if err != nil {
		return "", fmt.Errorf("read token file %s: %w", path, err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("token file %s is empty", path)
	}
	return tok, nil
}

func detectTokenKind(token string) string {
	switch {
	case strings.HasPrefix(token, serviceAccountTokenPrefix):
		return "service_account"
	case strings.HasPrefix(token, personalTokenPrefix):
		return "personal_api_token"
	default:
		return "bearer_token"
	}
}

func checkDistinctEnvTokens(env config.OGCTLEntrypoint) error {
	p := strings.TrimSpace(env.PlatformToken)
	t := strings.TrimSpace(env.TenantToken)
	if p != "" && t != "" && p == t {
		return errors.New("OPENGENT_PLATFORM_TOKEN and OPENGENT_TENANT_TOKEN must be distinct tokens (never reuse one token across platform and tenant planes)")
	}
	return nil
}

func resolvePlatformAuth(env config.OGCTLEntrypoint, tokenFile string) (authContext, error) {
	var token string
	if tokenFile != "" {
		var err error
		if token, err = readTokenFromFile(tokenFile); err != nil {
			return authContext{}, err
		}
	} else {
		if err := checkDistinctEnvTokens(env); err != nil {
			return authContext{}, err
		}
		token = strings.TrimSpace(env.PlatformToken)
	}
	if token == "" {
		return authContext{}, errors.New("OPENGENT_PLATFORM_TOKEN is required for `ogctl platform` (set a super_admin personal API token `ogt_...` or pass --token-file; OPENGENT_TENANT_TOKEN and OPENGENT_API_KEY are intentionally ignored)")
	}
	if strings.HasPrefix(token, serviceAccountTokenPrefix) {
		return authContext{}, errors.New("service account token (ogsa_...) cannot be used with `ogctl platform`; use a super_admin personal API token (ogt_...)")
	}
	return authContext{
		Plane:     planePlatform,
		Token:     token,
		TokenKind: detectTokenKind(token),
	}, nil
}

func resolveTenantAuth(env config.OGCTLEntrypoint, tenantFlag, tokenFile string) (authContext, error) {
	var token string
	if tokenFile != "" {
		var err error
		if token, err = readTokenFromFile(tokenFile); err != nil {
			return authContext{}, err
		}
	} else {
		if err := checkDistinctEnvTokens(env); err != nil {
			return authContext{}, err
		}
		token = strings.TrimSpace(env.TenantToken)
	}
	if token == "" {
		return authContext{}, errors.New("OPENGENT_TENANT_TOKEN is required for `ogctl tenant` (recommended: a tenant-scoped service account key `ogsa_...` or a tenant admin personal API token `ogt_...`, or pass --token-file; OPENGENT_PLATFORM_TOKEN and OPENGENT_API_KEY are intentionally ignored)")
	}
	tenant := strings.TrimSpace(tenantFlag)
	if tenant == "" {
		tenant = strings.TrimSpace(env.Tenant)
	}
	if tenant == "" {
		return authContext{}, errors.New("target tenant is required for `ogctl tenant` (pass --tenant SLUG|ID or set OPENGENT_TENANT)")
	}
	if isReservedPoolTenant(tenant) {
		return authContext{}, fmt.Errorf("tenant %q is the reserved platform shared pool; manage it with `ogctl platform` instead", tenant)
	}
	return authContext{
		Plane:     planeTenant,
		Token:     token,
		Tenant:    tenant,
		TokenKind: detectTokenKind(token),
	}, nil
}

func isReservedPoolTenant(ref string) bool {
	return ref == ids.PoolTenant || strings.EqualFold(ref, poolTenant)
}

func redactToken(token string) string {
	if token == "" {
		return ""
	}
	if len(token) <= 10 {
		return "***"
	}
	return token[:6] + "..." + token[len(token)-4:]
}

var sensitiveBodyKeys = map[string]bool{
	"api_key":               true,
	"api-key":               true,
	"x-api-key":             true,
	"x-goog-api-key":        true,
	"x-subscription-token":  true,
	"aws_secret_access_key": true,
	"secret_access_key":     true,
	"inference_api_key":     true,
	"management_api_key":    true,
	"client_secret":         true,
	"webhook_secret":        true,
	"service_account_json":  true,
	"private_key_pem":       true,
	"secret":                true,
	"password":              true,
	"current_password":      true,
	"new_password":          true,
	"initial_password":      true,
	"private_key":           true,
	"passphrase":            true,
	"kubeconfig":            true,
	"token":                 true,
	"access_token":          true,
	"refresh_token":         true,
	"bearer_token":          true,
	"pairing_credential":    true,
	"credential":            true,
	"credentials":           true,
	"authorization":         true,
}

func isSensitiveBodyKey(op opSpec, key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if sensitiveBodyKeys[k] {
		return true
	}
	return op.Domain == "secrets" && k == "value"
}

func redactSensitiveBody(op opSpec, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveBodyKey(op, k) {
				if val == nil {
					out[k] = nil
				} else if s, ok := val.(string); ok && s == "" {
					out[k] = ""
				} else {
					out[k] = "[REDACTED]"
				}
				continue
			}
			out[k] = redactSensitiveBody(op, val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactSensitiveBody(op, item)
		}
		return out
	default:
		return v
	}
}

func parseParamFlags(raw []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, kv := range raw {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("invalid --param %q: expected key=value", kv)
		}
		k = strings.TrimSpace(k)
		out[k] = append(out[k], v)
	}
	return out, nil
}

func loadJSONData(spec string, stdin io.Reader) (any, error) {
	var raw []byte
	var err error
	switch {
	case spec == "@-":
		raw, err = io.ReadAll(stdin)
	case strings.HasPrefix(spec, "@"):
		raw, err = os.ReadFile(spec[1:]) //nolint:gosec // CLI 显式读取用户指定的 JSON 文件
	default:
		raw = []byte(spec)
	}
	if err != nil {
		return nil, fmt.Errorf("read --data: %w", err)
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("invalid JSON in --data: %w", err)
	}
	return parsed, nil
}

type preparedRequest struct {
	Op             opSpec
	Method         string
	Path           string
	Query          url.Values
	TenantHeader   string
	IdempotencyKey string
	Body           any
	BodyPreview    any
	UploadFile     string
	ContentType    string
}

func validateMultiCloudRolloutReason(body any) error {
	obj, ok := body.(map[string]any)
	if !ok {
		return errors.New("operation updateMultiCloudRollout requires a JSON object body with a non-empty string reason")
	}
	raw, exists := obj["reason"]
	if !exists {
		return errors.New("operation updateMultiCloudRollout requires a non-empty string reason")
	}
	reason, ok := raw.(string)
	if !ok || strings.TrimSpace(reason) == "" {
		return errors.New("operation updateMultiCloudRollout requires a non-empty string reason")
	}
	return nil
}

func prepareCall(op opSpec, ac authContext, opts callOptions, stdin io.Reader) (preparedRequest, error) {
	if op.SessionOnly {
		if !cliSessionBearerAllowedOps[op.ID] || ac.TokenKind != "bearer_token" {
			return preparedRequest{}, fmt.Errorf("operation %s requires an interactive login session (cannot be called with an API token or service account key); perform it in admin-web", op.ID)
		}
	}
	if op.Streaming {
		return preparedRequest{}, fmt.Errorf("operation %s is a streaming endpoint (%s) and is not supported by buffered `ogctl call`", op.ID, op.ResponseContentType)
	}
	if op.Risk == riskHigh && !opts.DryRun && !opts.Yes {
		return preparedRequest{}, fmt.Errorf("high-risk operation %s requires --yes (preview the resolved request first with --dry-run)", op.ID)
	}

	params, err := parseParamFlags(opts.Params)
	if err != nil {
		return preparedRequest{}, err
	}

	used := map[string]bool{}
	path := op.Path

	for _, p := range op.PathParams {
		vals := params[p.Name]
		var val string
		if p.Name == "tenant" && ac.Plane == planeTenant {
			if len(vals) > 0 && vals[0] != ac.Tenant {
				return preparedRequest{}, fmt.Errorf("param tenant=%q conflicts with active tenant %q", vals[0], ac.Tenant)
			}
			val = ac.Tenant
		} else {
			if len(vals) == 0 {
				return preparedRequest{}, fmt.Errorf("missing required path parameter %q (pass -p %s=...)", p.Name, p.Name)
			}
			if len(vals) > 1 {
				return preparedRequest{}, fmt.Errorf("path parameter %q provided multiple times", p.Name)
			}
			val = vals[0]
		}
		if val == "" {
			return preparedRequest{}, fmt.Errorf("path parameter %q must not be empty", p.Name)
		}
		if val == "." || val == ".." || strings.ContainsAny(val, "/\\?\r\n\x00") {
			return preparedRequest{}, fmt.Errorf("path parameter %q contains forbidden path characters", p.Name)
		}
		used[p.Name] = true
		path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(val))
	}

	q := url.Values{}
	for _, qp := range op.QueryParams {
		vals := params[qp.Name]
		if qp.Required && len(vals) == 0 {
			return preparedRequest{}, fmt.Errorf("missing required query parameter %q (pass -p %s=...)", qp.Name, qp.Name)
		}
		for _, v := range vals {
			q.Add(qp.Name, v)
		}
		if len(vals) > 0 {
			used[qp.Name] = true
		}
	}

	for k := range params {
		if !used[k] {
			return preparedRequest{}, fmt.Errorf("unknown parameter %q for %s (run `ogctl %s describe %s` to see valid parameters)", k, op.ID, ac.Plane, op.ID)
		}
	}

	tenantHeader := ""
	switch op.TenantBind {
	case tenantBindHeader:
		tenantHeader = ac.Tenant
	case tenantBindPool:
		tenantHeader = ids.PoolTenant
	}

	var body any
	var preview any
	ct := ""
	switch {
	case opts.UploadFile != "" && opts.Data != "":
		return preparedRequest{}, errors.New("cannot specify both --data and --file")
	case opts.UploadFile != "":
		if op.RequestContentType == "" || op.RequestContentType == "application/json" {
			return preparedRequest{}, fmt.Errorf("operation %s expects JSON body, not binary --file (use --data @file.json)", op.ID)
		}
		info, err := os.Stat(opts.UploadFile)
		if err != nil {
			return preparedRequest{}, fmt.Errorf("stat --file %s: %w", opts.UploadFile, err)
		}
		if info.IsDir() {
			return preparedRequest{}, fmt.Errorf("--file %s is a directory", opts.UploadFile)
		}
		ct = op.RequestContentType
		if !opts.DryRun {
			raw, err := os.ReadFile(opts.UploadFile) //nolint:gosec // CLI 显式读取待上传文件
			if err != nil {
				return preparedRequest{}, fmt.Errorf("read --file %s: %w", opts.UploadFile, err)
			}
			body = rawBody{contentType: ct, data: raw}
		}
		preview = map[string]any{"file": opts.UploadFile, "bytes": info.Size(), "content_type": ct}
	case opts.Data != "":
		if op.RequestContentType != "" && op.RequestContentType != "application/json" {
			return preparedRequest{}, fmt.Errorf("operation %s expects %s upload; use --file PATH", op.ID, op.RequestContentType)
		}
		parsed, err := loadJSONData(opts.Data, stdin)
		if err != nil {
			return preparedRequest{}, err
		}
		body = parsed
		preview = parsed
		ct = "application/json"
	}

	if op.ID == "updateMultiCloudRollout" {
		if err := validateMultiCloudRolloutReason(body); err != nil {
			return preparedRequest{}, err
		}
	}

	if isBinaryResponse(op.ResponseContentType) && !opts.DryRun && opts.OutFile == "" {
		return preparedRequest{}, fmt.Errorf("operation %s returns binary %s; pass --out FILE to save it", op.ID, op.ResponseContentType)
	}

	idemKey := strings.TrimSpace(opts.IdempotencyKey)
	if idemKey == "" && op.Idempotent {
		idemKey = "ogctl-" + randHex(16)
	}

	return preparedRequest{
		Op:             op,
		Method:         op.Method,
		Path:           path,
		Query:          q,
		TenantHeader:   tenantHeader,
		IdempotencyKey: idemKey,
		Body:           body,
		BodyPreview:    preview,
		UploadFile:     opts.UploadFile,
		ContentType:    ct,
	}, nil
}

func isBinaryResponse(ct string) bool {
	return ct == "application/zip" || strings.HasPrefix(ct, "image/") || ct == "application/octet-stream"
}

func (p preparedRequest) fullPath() string {
	if len(p.Query) == 0 {
		return p.Path
	}
	return p.Path + "?" + p.Query.Encode()
}

func executeCall(c *client, ac authContext, op opSpec, opts callOptions, stdin io.Reader, stdout io.Writer) error {
	prep, err := prepareCall(op, ac, opts, stdin)
	if err != nil {
		return err
	}

	if opts.DryRun {
		hdrs := map[string]string{}
		if !op.Public {
			hdrs["Authorization"] = "Bearer " + redactToken(ac.Token)
		}
		if prep.TenantHeader != "" {
			hdrs["X-OpenGent-Tenant"] = prep.TenantHeader
		}
		if prep.IdempotencyKey != "" {
			hdrs["Idempotency-Key"] = prep.IdempotencyKey
		}
		if prep.ContentType != "" {
			hdrs["Content-Type"] = prep.ContentType
		}
		out := map[string]any{
			"dry_run":        true,
			"plane":          ac.Plane,
			"domain":         op.Domain,
			"operation":      op.ID,
			"risk":           op.Risk,
			"method":         prep.Method,
			"url":            c.base + "/api/v1" + prep.fullPath(),
			"headers":        hdrs,
			"idempotent":     op.Idempotent,
			"all_pages":      opts.AllPages,
			"wait_operation": opts.Wait,
		}
		if prep.BodyPreview != nil {
			out["body"] = redactSensitiveBody(op, prep.BodyPreview)
		}
		return writeJSON(stdout, out, opts.Compact)
	}

	if opts.AllPages {
		if !op.HasPagination {
			return fmt.Errorf("operation %s does not support cursor pagination (no page_token parameter)", op.ID)
		}
		return executePaginated(c, ac, prep, opts, stdout)
	}

	if op.ResponseContentType != "" && op.ResponseContentType != "application/json" {
		if opts.OutFile != "" {
			return executeDownload(c, ac, prep, opts, stdout)
		}
		r := doWithRetry(c, ac, prep)
		if r.err != nil {
			return r.err
		}
		if r.status >= 400 {
			return formatAPIError(op.ID, r)
		}
		_, err := stdout.Write(r.raw)
		return err
	}

	r := doWithRetry(c, ac, prep)
	if r.err != nil {
		return r.err
	}
	if r.status >= 400 {
		return formatAPIError(op.ID, r)
	}

	if r.status == http.StatusNoContent || len(bytes.TrimSpace(r.raw)) == 0 {
		return writeJSON(stdout, map[string]any{
			"operation": op.ID,
			"status":    r.status,
			"ok":        true,
		}, opts.Compact)
	}

	var payload any
	if err := json.Unmarshal(r.raw, &payload); err != nil {
		return fmt.Errorf("decode %s response (HTTP %d): %w", op.ID, r.status, err)
	}

	if opts.Wait {
		if opID := extractAsyncOperationID(payload); opID != "" {
			timeout := opts.WaitTimeout
			if timeout <= 0 {
				timeout = defaultWaitTimeout
			}
			interval := opts.WaitInterval
			if interval <= 0 {
				interval = defaultWaitInterval
			}
			pollBase := "/operations/"
			if op.Domain == "model-gateway" {
				pollBase = "/model-gateway/operations/"
			}
			finalOp, waitErr := waitForOperationAt(c, ac, prep.TenantHeader, pollBase, opID, timeout, interval)
			if m, ok := payload.(map[string]any); ok {
				m["operation_final"] = finalOp
			}
			if writeErr := writeOutput(payload, opts, stdout); writeErr != nil {
				return writeErr
			}
			return waitErr
		}
	}

	return writeOutput(payload, opts, stdout)
}

func executeDownload(c *client, ac authContext, prep preparedRequest, opts callOptions, stdout io.Writer) error {
	req, err := http.NewRequest(prep.Method, c.base+"/api/v1"+prep.fullPath(), nil) //nolint:gosec // CLI 平台地址由配置决定
	if err != nil {
		return fmt.Errorf("create download request: %w", redactRequestURL(err))
	}
	if !prep.Op.Public {
		req.Header.Set("Authorization", "Bearer "+ac.Token)
	}
	if prep.TenantHeader != "" {
		req.Header.Set("X-OpenGent-Tenant", prep.TenantHeader)
	}
	resp, err := c.http.Do(req) //nolint:gosec // 同上
	if err != nil {
		return fmt.Errorf("%s %s: %w", prep.Method, req.URL.EscapedPath(), redactRequestURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		r := response{status: resp.StatusCode, header: resp.Header, raw: raw}
		_ = json.Unmarshal(raw, &r.body)
		return formatAPIError(prep.Op.ID, r)
	}
	f, err := os.OpenFile(opts.OutFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // CLI 输出文件
	if err != nil {
		return fmt.Errorf("create --out %s: %w", opts.OutFile, err)
	}
	n, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("write --out %s: %w", opts.OutFile, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close --out %s: %w", opts.OutFile, closeErr)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = prep.Op.ResponseContentType
	}
	return writeJSON(stdout, map[string]any{
		"operation":    prep.Op.ID,
		"status":       resp.StatusCode,
		"content_type": ct,
		"bytes":        n,
		"out":          opts.OutFile,
	}, opts.Compact)
}

func executePaginated(c *client, ac authContext, prep preparedRequest, opts callOptions, stdout io.Writer) error {
	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = defaultMaxPages
	}
	var items []any
	var lastPage map[string]any
	pages := 0
	truncated := false
	nextToken := prep.Query.Get("page_token")

	for {
		pages++
		pagePrep := prep
		pagePrep.Query = cloneValues(prep.Query)
		if nextToken != "" {
			pagePrep.Query.Set("page_token", nextToken)
		} else {
			pagePrep.Query.Del("page_token")
		}
		r := doWithRetry(c, ac, pagePrep)
		if r.err != nil {
			return r.err
		}
		if r.status >= 400 {
			return formatAPIError(prep.Op.ID, r)
		}
		var page map[string]any
		if err := json.Unmarshal(r.raw, &page); err != nil {
			return fmt.Errorf("decode %s page %d: %w", prep.Op.ID, pages, err)
		}
		lastPage = page
		if arr, ok := page["items"].([]any); ok {
			items = append(items, arr...)
		}
		tok, _ := page["next_page_token"].(string)
		if tok == "" {
			break
		}
		if pages >= maxPages {
			truncated = true
			nextToken = tok
			break
		}
		nextToken = tok
	}

	if items == nil {
		items = []any{}
	}
	out := map[string]any{
		"items":         items,
		"pages_fetched": pages,
		"truncated":     truncated,
	}
	if truncated {
		out["next_page_token"] = nextToken
	}
	if total, ok := lastPage["total"]; ok {
		out["total"] = total
	}
	return writeOutput(out, opts, stdout)
}

func doWithRetry(c *client, ac authContext, prep preparedRequest) response {
	canRetry := prep.Method == http.MethodGet || prep.Method == http.MethodHead || (prep.Op.Idempotent && prep.IdempotencyKey != "")
	maxAttempts := 1
	if canRetry {
		maxAttempts = 3
	}
	var r response
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var reqOpts []opt
		if !prep.Op.Public {
			reqOpts = append(reqOpts, as(ac.Token, prep.TenantHeader))
		} else if prep.TenantHeader != "" {
			reqOpts = append(reqOpts, header("X-OpenGent-Tenant", prep.TenantHeader))
		}
		if prep.IdempotencyKey != "" {
			reqOpts = append(reqOpts, header("Idempotency-Key", prep.IdempotencyKey))
		}
		r = c.do(prep.Method, "/api/v1"+prep.fullPath(), prep.Body, reqOpts...)
		if r.err == nil && !isRetryableStatus(r.status) {
			return r
		}
		if attempt < maxAttempts {
			time.Sleep(time.Duration(attempt) * 250 * time.Millisecond)
		}
	}
	return r
}

func isRetryableStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

func formatAPIError(opID string, r response) error {
	reqID := r.header.Get("X-Request-Id")
	if e, ok := r.body["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		msg, _ := e["message"].(string)
		var b strings.Builder
		fmt.Fprintf(&b, "%s failed: HTTP %d", opID, r.status)
		if code != "" {
			b.WriteString(" [" + code + "]")
		}
		if msg != "" {
			b.WriteString(": " + msg)
		}
		if details, ok := e["details"]; ok && details != nil {
			if raw, err := json.Marshal(details); err == nil {
				b.WriteString(" details=" + string(raw))
			}
		}
		if reqID != "" {
			b.WriteString(" request_id=" + reqID)
		}
		return errors.New(b.String())
	}
	if reqID != "" {
		return fmt.Errorf("%s failed: HTTP %d request_id=%s", opID, r.status, reqID)
	}
	return fmt.Errorf("%s failed: HTTP %d", opID, r.status)
}

func extractAsyncOperationID(payload any) string {
	m, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	if opObj, ok := m["operation"].(map[string]any); ok {
		if id, _ := opObj["id"].(string); strings.HasPrefix(id, "op_") {
			return id
		}
	}
	if id, _ := m["operation_id"].(string); strings.HasPrefix(id, "op_") {
		return id
	}
	if id, _ := m["id"].(string); strings.HasPrefix(id, "op_") {
		return id
	}
	return ""
}

func waitForOperation(c *client, ac authContext, tenantHeader, opID string, timeout, interval time.Duration) (map[string]any, error) {
	return waitForOperationAt(c, ac, tenantHeader, "/operations/", opID, timeout, interval)
}

func waitForOperationAt(c *client, ac authContext, tenantHeader, basePath, opID string, timeout, interval time.Duration) (map[string]any, error) {
	deadline := time.Now().Add(timeout)
	for {
		r := c.call(http.MethodGet, basePath+url.PathEscape(opID), nil, as(ac.Token, tenantHeader))
		if r.err != nil {
			return nil, fmt.Errorf("poll operation %s: %w", opID, r.err)
		}
		if r.status >= 400 {
			return nil, formatAPIError("getOperation", r)
		}
		st, _ := r.body["status"].(string)
		switch st {
		case "succeeded":
			return r.body, nil
		case "failed", "cancelled":
			msg, _ := r.body["error_message"].(string)
			if msg == "" {
				msg, _ = r.body["error"].(string)
			}
			if msg != "" {
				return r.body, fmt.Errorf("operation %s %s: %s", opID, st, msg)
			}
			return r.body, fmt.Errorf("operation %s %s", opID, st)
		}
		if time.Now().After(deadline) {
			return r.body, fmt.Errorf("wait for operation %s timed out after %s (last status: %s)", opID, timeout, st)
		}
		time.Sleep(interval)
	}
}

func writeOutput(v any, opts callOptions, stdout io.Writer) error {
	if opts.OutFile != "" {
		var buf bytes.Buffer
		if err := writeJSON(&buf, v, opts.Compact); err != nil {
			return err
		}
		if err := os.WriteFile(opts.OutFile, buf.Bytes(), 0o600); err != nil { //nolint:gosec // CLI 输出文件
			return fmt.Errorf("write --out %s: %w", opts.OutFile, err)
		}
		return writeJSON(stdout, map[string]any{"out": opts.OutFile, "bytes": buf.Len()}, opts.Compact)
	}
	return writeJSON(stdout, v, opts.Compact)
}

func writeJSON(w io.Writer, v any, compact bool) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if !compact {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vals := range v {
		out[k] = slices.Clone(vals)
	}
	return out
}
