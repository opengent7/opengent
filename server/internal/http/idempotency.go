package http

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const idempotencyHeader = "Idempotency-Key"

const idempotencyCompletionTimeout = 5 * time.Second

const IdempotencyFingerprintLabel = "idempotency-fingerprint/v1"

var errIdempotentReplayedFailure = errors.New("replayed cached failure response")

type IdempotencyStore interface {
	Reserve(ctx context.Context, tenantID, userID, key, fingerprint string) (*service.CachedHTTPResponse, error)
	// 持久化加密响应成功后才可发往客户端。
	Complete(ctx context.Context, tenantID, userID, key, fingerprint string, response service.CachedHTTPResponse) error
	RecordReplay(ctx context.Context, tenantID, userID string, entry audit.Entry) error
}

var instanceManagedIdempotency = map[string]bool{
	"CreateInstance": true, "StartInstance": true, "StopInstance": true, "DeleteInstance": true,
	"UndeleteInstance": true, "RetryInstance": true, "HibernateInstance": true, "WakeInstance": true,
	"RestartInstance": true, "KeepInstanceAwake": true,
}

// 返回一次性凭据或非幂等瞬态探测的操作禁止幂等缓存，防重放再次泄露凭据或复用过时结果。
var credentialResponseOperations = map[string]bool{
	"CreateTenant":                          true, // 可能返回初始密码
	"ConnectInstance":                       true,
	"CreateGatewayTicket":                   true,
	"CreateRegistrationToken":               true,
	"CreateNativeAuthorization":             true,
	"CreateMyAPIToken":                      true,
	"CreateServiceAccountKey":               true,
	"ConnectBreakGlassGrant":                true,
	"CreateMcpConnection":                   true,
	"OpenInstancePreview":                   true, // 含一次性票据
	"OpenInstanceIde":                       true, // 含一次性票据
	"CreateMyModelKey":                      true,
	"RotateMyModelKey":                      true,
	"DetectModelGatewayProtocols":           true, // 可能含未保存 api_key
	"FetchModelGatewayUpstreamModels":       true, // 可能含未保存 api_key
	"EvaluateModelGatewayPolicies":          true, // 实时策略干跑
	"FinishModelGatewayProviderPluginOAuth": true, // 含一次性 OAuth code
	"AddModelGatewayProviderPluginAPIKey":   true, // 含明文 api_key
}

// 实时连通性/凭据探测与短时一次性登录操作不复用历史缓存结果（保留 OpenAPI 契约中的可选 Idempotency-Key 头）。
var transientProbeOperations = map[string]bool{
	"TestMcpServer":                        true,
	"DiscoverMcpServerOAuth":               true,
	"AuthorizeMcpServerOAuth":              true,
	"TestAlertChannel":                     true,
	"TestTenantOtlpExporter":               true,
	"StartModelGatewayProviderPluginOAuth": true,
	"SyncModelGatewayProviderPlugin":       true,
	"ProbeSkillSource":                     true,
	"TestModelProvider":                    true,
	"TestModelGatewayProvider":             true,
	"TestTenantSSO":                        true,
	"CheckSandboxDriver":                   true,
	"VerifyTargetSandboxCredential":        true,
	"CheckK8sCredential":                   true,
	"VerifyTargetK8sCredential":            true,
	"PreviewDeleteInstances":               true,
	"StartModelGatewayDeviceSignin":        true,
	"RefreshModelGatewayAccountUsage":      true,
	"CheckModelGatewayProviderManagement":  true,
	"SyncModelGatewayProviderBackendCosts": true,
	"SyncModelGatewayProviderModels":       true,
	"SyncAgentUpstreamVersions":            true,
}

// 大体积流式二进制上传本身按路径键幂等覆盖，跳过内存缓冲与指纹缓存避免单请求占满内存。
var streamingIdempotentOperations = map[string]bool{
	"UploadAgentArtifact": true,
}

func idempotencyWrites(store IdempotencyStore, fingerprintKey []byte, logger *slog.Logger, ops map[string]operation,
	writeError func(*gin.Context, *slog.Logger, *errs.Error),
) gin.HandlerFunc {
	byRoute := map[string]struct {
		name string
		op   operation
	}{}
	for name, op := range ops {
		byRoute[op.route] = struct {
			name string
			op   operation
		}{name, op}
	}
	return func(c *gin.Context) {
		meta, ok := byRoute[c.Request.Method+" "+c.FullPath()]
		key := c.GetHeader(idempotencyHeader)
		if !ok || !meta.op.write || meta.op.public || instanceManagedIdempotency[meta.name] ||
			credentialResponseOperations[meta.name] || transientProbeOperations[meta.name] ||
			streamingIdempotentOperations[meta.name] || key == "" {
			c.Next()
			return
		}
		if len(key) > 128 {
			writeError(c, logger, errs.New(errs.CodeInvalidArgument, "Idempotency-Key must be at most 128 characters").WithDetails(map[string]any{"field": idempotencyHeader}))
			c.Abort()
			return
		}
		id, ok := auth.FromContext(c.Request.Context())
		if !ok || store == nil || len(fingerprintKey) == 0 {
			writeError(c, logger, errs.New(errs.CodeUnavailable, "idempotency is unavailable"))
			c.Abort()
			return
		}
		tenantID := ""
		if sc, ok := tenant.FromContext(c.Request.Context()); ok {
			tenantID = sc.TenantID
		}
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeError(c, logger, payloadTooLarge(tooLarge.Limit))
			} else {
				writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err))
			}
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		fingerprint := requestFingerprint(fingerprintKey, c.Request, body)
		cached, err := store.Reserve(c.Request.Context(), tenantID, id.UserID, key, fingerprint)
		if err != nil {
			writeError(c, logger, errs.From(err))
			c.Abort()
			return
		}
		if cached != nil {
			resourceID := c.Param(meta.op.resourceParam)
			if resourceID == "" && meta.op.resourceType == "user" && strings.HasPrefix(c.FullPath(), BaseURL+"/me") {
				resourceID = id.UserID
			}
			if meta.op.resourceParam == "tenant" && tenantID != "" {
				resourceID = tenantID
			}
			result := audit.ResultSuccess
			if cached.Status >= http.StatusBadRequest {
				result = audit.ResultFailure
			}
			if meta.name != "ChangeMyPassword" || !isChangePasswordThrottled(cached.Body) {
				if err := store.RecordReplay(c.Request.Context(), tenantID, id.UserID, audit.Entry{
					Action: meta.op.id, ResourceType: meta.op.resourceType, ResourceID: resourceID, Result: result,
				}); err != nil {
					writeError(c, logger, errs.Wrap(errs.CodeInternal, "record idempotent replay", err))
					c.Abort()
					return
				}
			}
			writeCached(c, regateEnvironment(*cached))
			if cached.Status >= http.StatusBadRequest {
				// 通知外层审计中间件标记失败写入；响应已写完，不会覆写缓存响应体。
				_ = c.Error(errIdempotentReplayedFailure)
			}
			c.Abort()
			return
		}

		underlying := c.Writer
		buffered := newBufferedResponseWriter(underlying)
		c.Writer = buffered
		defer func() { c.Writer = underlying }()
		c.Next()
		c.Writer = underlying
		response := service.CachedHTTPResponse{Status: buffered.Status(), Header: responseHeaders(underlying.Header()), Body: buffered.body.Bytes()}
		completeCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), idempotencyCompletionTimeout)
		err = store.Complete(completeCtx, tenantID, id.UserID, key, fingerprint, response)
		cancel()
		if err != nil {
			logger.ErrorContext(c.Request.Context(), "complete idempotent request", "operation", meta.op.id, "error", err)
			clearResponseHeaders(underlying.Header())
			writeError(c, logger, errs.New(errs.CodeUnavailable, "request completed but its idempotent response could not be saved").WithDetails(map[string]any{"status": "pending"}))
			return
		}
		underlying.WriteHeader(response.Status)
		_, _ = underlying.Write(response.Body)
	}
}

// 用 HMAC-SHA256 而非裸 SHA-256，防止读库者离线穷举请求体中的弱口令/凭据。
func requestFingerprint(key []byte, r *http.Request, body []byte) string {
	h := hmac.New(sha256.New, key)
	_, _ = io.WriteString(h, r.Method+"\n"+r.URL.EscapedPath()+"\n"+r.URL.RawQuery+"\n")
	_, _ = h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func isChangePasswordThrottled(raw []byte) bool {
	var body errs.Body
	if err := json.Unmarshal(raw, &body); err != nil {
		return false
	}
	return body.Error.Code == errs.CodeRateLimited || body.Error.Code == errs.CodeAccountLocked
}

func responseHeaders(header http.Header) http.Header {
	out := header.Clone()
	out.Del(requestIDHeader)
	return out
}

func clearResponseHeaders(header http.Header) {
	requestID := header.Get(requestIDHeader)
	for key := range header {
		header.Del(key)
	}
	if requestID != "" {
		header.Set(requestIDHeader, requestID)
	}
}

func writeCached(c *gin.Context, response service.CachedHTTPResponse) {
	requestID := c.Writer.Header().Get(requestIDHeader)
	for k := range c.Writer.Header() {
		c.Writer.Header().Del(k)
	}
	for k, values := range response.Header {
		for _, value := range values {
			c.Writer.Header().Add(k, value)
		}
	}
	if requestID != "" {
		c.Writer.Header().Set(requestIDHeader, requestID)
	}
	c.Writer.Header().Set("Idempotent-Replayed", "true")
	c.Writer.WriteHeader(response.Status)
	_, _ = c.Writer.Write(response.Body)
}

type bufferedResponseWriter struct {
	gin.ResponseWriter
	body        bytes.Buffer
	status      int
	size        int
	wroteHeader bool
}

func newBufferedResponseWriter(w gin.ResponseWriter) *bufferedResponseWriter {
	return &bufferedResponseWriter{ResponseWriter: w, status: http.StatusOK}
}

func (w *bufferedResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status, w.wroteHeader = code, true
}

func (w *bufferedResponseWriter) WriteHeaderNow() { w.WriteHeader(w.status) }

func (w *bufferedResponseWriter) Write(p []byte) (int, error) {
	w.WriteHeaderNow()
	n, err := w.body.Write(p)
	w.size += n
	return n, err
}

func (w *bufferedResponseWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *bufferedResponseWriter) Status() int { return w.status }

func (w *bufferedResponseWriter) Size() int { return w.size }

func (w *bufferedResponseWriter) Written() bool { return w.wroteHeader }

func (w *bufferedResponseWriter) Flush() { w.WriteHeaderNow() }

func (w *bufferedResponseWriter) CloseNotify() <-chan bool { return w.ResponseWriter.CloseNotify() }

func (w *bufferedResponseWriter) Pusher() http.Pusher { return w.ResponseWriter.Pusher() }

func (w *bufferedResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("hijacking is unavailable for idempotent writes")
}

var _ gin.ResponseWriter = (*bufferedResponseWriter)(nil)

// 防幂等重放返回过期环境状态：仅将顶层 instance 改写为 confirming/pending 并补齐旧缓存 environment_id。
func regateEnvironment(resp service.CachedHTTPResponse) service.CachedHTTPResponse {
	if resp.Status >= http.StatusBadRequest || !bytes.Contains(resp.Body, []byte(`"ins_`)) {
		return resp
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return resp
	}
	changed := regateInstance(doc)
	if raw, ok := doc["instance"]; ok {
		var inst map[string]json.RawMessage
		if json.Unmarshal(raw, &inst) == nil && regateInstance(inst) {
			b, err := json.Marshal(inst)
			if err != nil {
				return resp
			}
			doc["instance"], changed = b, true
		}
	}
	if !changed {
		return resp
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return resp
	}
	resp.Body = body
	if resp.Header != nil {
		resp.Header = resp.Header.Clone()
		resp.Header.Del("Content-Length")
	}
	return resp
}

func regateInstance(obj map[string]json.RawMessage) bool {
	var id string
	if _, ok := obj["desired_state"]; !ok || json.Unmarshal(obj["id"], &id) != nil || !strings.HasPrefix(id, "ins_") {
		return false
	}
	if _, ok := obj["environment_id"]; !ok {
		obj["environment_id"], _ = json.Marshal(envid.ForInstance(id))
	}
	obj["environment_id_status"] = json.RawMessage(`"confirming"`)
	obj["environment_id_pending"] = json.RawMessage(`true`)
	return true
}
