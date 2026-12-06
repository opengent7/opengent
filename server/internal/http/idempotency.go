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

// IdempotencyFingerprintLabel 是请求指纹 HMAC 密钥从主密钥派生时的用途标签（secret.Box.DeriveKey）。
const IdempotencyFingerprintLabel = "idempotency-fingerprint/v1"

var errIdempotentReplayedFailure = errors.New("replayed cached failure response")

// IdempotencyStore 持久化通用写接口的预约与加密响应。
type IdempotencyStore interface {
	// Reserve 预约写请求；匹配的已完成请求返回缓存响应。
	Reserve(ctx context.Context, tenantID, userID, key, fingerprint string) (*service.CachedHTTPResponse, error)
	// Complete 保存预约请求的加密响应，完成后才可向客户端发送。
	Complete(ctx context.Context, tenantID, userID, key, fingerprint string, response service.CachedHTTPResponse) error
	// RecordReplay 为缓存命中记录独立审计，使重放请求也可追溯。
	RecordReplay(ctx context.Context, tenantID, userID string, entry audit.Entry) error
}

var instanceManagedIdempotency = map[string]bool{
	"CreateInstance": true, "StartInstance": true, "StopInstance": true, "DeleteInstance": true,
	"UndeleteInstance": true, "RetryInstance": true, "HibernateInstance": true, "WakeInstance": true,
	"RestartInstance": true, "KeepInstanceAwake": true,
}

// credentialResponseOperations return secret material that is valid only for the
// caller of this request. Even encrypted response caching would extend that
// material's lifetime and allow an Idempotency-Key replay to disclose it again.
var credentialResponseOperations = map[string]bool{
	"CreateTenant":                    true, // may return a generated initial password
	"ConnectInstance":                 true, // returns a one-time pairing credential
	"CreateGatewayTicket":             true, // returns a one-time gateway ticket
	"CreateRegistrationToken":         true, // returns a one-time node enrollment token
	"CreateNativeAuthorization":       true, // returns a one-time desktop authorization code
	"CreateMyAPIToken":                true, // returns a personal token only at creation
	"CreateServiceAccountKey":         true, // returns a service account key only at creation
	"ConnectBreakGlassGrant":          true, // returns a one-time read-only pairing credential or assertion
	"CreateMcpConnection":             true, // returns a one-time MCP connection assertion
	"OpenInstancePreview":             true, // returns a preview URL carrying a one-time gateway ticket
	"OpenInstanceIde":                 true, // returns an IDE preview URL carrying a one-time gateway ticket
	"CreateMyModelKey":                true, // returns a model gateway virtual key only at issuance
	"RotateMyModelKey":                true, // returns the rotated virtual key only once
	"DetectModelGatewayProtocols":     true, // transient upstream probe: may carry an unsaved api_key and should never be replayed
	"FetchModelGatewayUpstreamModels": true, // transient upstream fetch: may carry an unsaved api_key and should never be replayed
	"EvaluateModelGatewayPolicies":    true, // stateless dry-run policy simulator evaluated against live rules and clock
}

// idempotencyWrites 的 fingerprintKey 是请求指纹的 HMAC 密钥；为空时带 Idempotency-Key 的写请求返回 UNAVAILABLE。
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
			credentialResponseOperations[meta.name] || key == "" {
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
				// The outer audit middleware uses the returned error to distinguish failed writes.
				// The response is already complete, so the guard will not replace the cached body.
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

// requestFingerprint 是请求的 HMAC-SHA256 指纹（以主密钥派生的密钥为键）。请求体可能含 SSH 密码、API Key 等凭据，
// 指纹在数据库中保存 24 小时；用不带密钥的 SHA-256 时，能读库的人可以离线穷举弱口令，HMAC 让指纹在没有主密钥时无法验证猜测。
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

// WriteHeader 保留首个状态码，直到幂等响应持久化成功才发送给客户端。
func (w *bufferedResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status, w.wroteHeader = code, true
}

// WriteHeaderNow 在缓冲区确认状态，不提交底层响应。
func (w *bufferedResponseWriter) WriteHeaderNow() { w.WriteHeader(w.status) }

// Write 缓冲正文，让保存幂等响应失败时仍能返回错误。
func (w *bufferedResponseWriter) Write(p []byte) (int, error) {
	w.WriteHeaderNow()
	n, err := w.body.Write(p)
	w.size += n
	return n, err
}

// WriteString 与 Write 共用缓冲逻辑，避免字符串响应提前发送。
func (w *bufferedResponseWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// Status 返回将用于缓存的状态码，默认为 200。
func (w *bufferedResponseWriter) Status() int { return w.status }

// Size 返回缓冲的正文长度，用于 Gin 的响应统计。
func (w *bufferedResponseWriter) Size() int { return w.size }

// Written 报告缓冲响应是否已确认状态码。
func (w *bufferedResponseWriter) Written() bool { return w.wroteHeader }

// Flush 只确认缓冲状态，避免绕过幂等响应的持久化。
func (w *bufferedResponseWriter) Flush() { w.WriteHeaderNow() }

// CloseNotify 保留底层连接的断开通知。
func (w *bufferedResponseWriter) CloseNotify() <-chan bool { return w.ResponseWriter.CloseNotify() }

// Pusher 保留底层响应对 HTTP/2 推送的支持。
func (w *bufferedResponseWriter) Pusher() http.Pusher { return w.ResponseWriter.Pusher() }

// Hijack 拒绝接管连接，因为原始连接写入无法参与幂等缓存。
func (w *bufferedResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("hijacking is unavailable for idempotent writes")
}

var _ gin.ResponseWriter = (*bufferedResponseWriter)(nil)

// regateEnvironment 让重放的缓存响应不携带过期的环境 ID 采用状态（plan-client-instance-environment §6.2）：缓存期间发布闸门或
// 实例状态可能已变，重放中的实例一律改为 environment_id_status=confirming、environment_id_pending=true，客户端随后以
// GET 取得当前值；升级前缓存的响应缺少这些必填字段，同时补齐 environment_id（由实例 ID 派生）。只处理已知位置：顶层是
// Instance，或顶层的 instance 字段（InstanceOperation、UpgradeInstanceResponse）；其他对象（例如标签）不改。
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

// regateInstance 在 obj 是 Instance（id 以 ins_ 开头且带 desired_state）时改写环境 ID 字段，返回是否改写。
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
