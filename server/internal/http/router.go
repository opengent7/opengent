// Package http 组装控制面的 HTTP 处理链：路径改写、中间件、生成的路由与统一错误格式。
package http

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/http/actionpath"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
)

// BaseURL 是平台 API 前缀（需求文档 §15.1）。
const BaseURL = "/api/v1"

const requestIDHeader = "X-Request-Id"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// Options 是 HTTP 处理链的可选配置。
type Options struct {
	// Authenticator 校验 Access Token；为 nil 时所有需要认证的接口返回 UNAUTHENTICATED。
	Authenticator Authenticator
	// ServiceAccountLimiter 按服务账号限流；为 nil 时不限流。
	ServiceAccountLimiter RateLimiter
	// Tenants 解析租户作用域接口的当前租户。
	Tenants TenantResolver
	// Audit 记录写操作的失败审计。
	Audit FailureRecorder
	// Idempotency 为认证写请求持久化 Idempotency-Key 与加密响应。
	Idempotency IdempotencyStore
	// IdempotencyFingerprintKey 是 Idempotency-Key 请求指纹的 HMAC 密钥（由主密钥以 IdempotencyFingerprintLabel 派生）；
	// 为空时带 Idempotency-Key 的通用写请求返回 UNAVAILABLE。
	IdempotencyFingerprintKey []byte
	// Translator 按 Accept-Language 本地化错误 message；为 nil 时使用内置文案。
	Translator *i18n.Translator
	// TrustedProxies 是可信反向代理的 IP 或 CIDR，只有来自它们的 X-Forwarded-For 才被采信；为空表示不信任任何代理。
	TrustedProxies []string
	// MaxBodyBytes 是请求体大小上限；超过时返回 413 PAYLOAD_TOO_LARGE。0 表示 DefaultMaxBodyBytes。
	MaxBodyBytes int64
}

// DefaultMaxBodyBytes 是请求体大小的默认上限（最大的请求是 256 KiB 品牌图片的 Base64）。
const DefaultMaxBodyBytes = 1 << 20

// NewHandler 返回控制面的 http.Handler。
func NewHandler(logger *slog.Logger, api gen.StrictServerInterface, opts Options) (http.Handler, error) {
	gin.SetMode(gin.ReleaseMode)
	tr := opts.Translator
	if tr == nil {
		tr = i18n.MustNew()
	}
	writeError := func(c *gin.Context, logger *slog.Logger, e *errs.Error) {
		_ = c.Error(e)
		writeLocalizedError(c, logger, tr, e)
	}
	engine := gin.New()
	engine.ContextWithFallback = true // 让 *gin.Context 透传 request context 中的日志字段
	if err := engine.SetTrustedProxies(opts.TrustedProxies); err != nil {
		return nil, fmt.Errorf("trusted proxies: %w", err)
	}
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	limits, err := bodyLimits()
	if err != nil {
		return nil, err
	}
	engine.Use(requestID(), clientInfo(), accessLog(logger), recovery(logger, writeError))

	ops, err := loadOperations()
	if err != nil {
		return nil, err
	}
	// 在生成代码绑定请求前认证并建立审计范围，解析失败也属于已认证写请求。
	middlewares := []gen.StrictMiddlewareFunc{
		resolveTenant(opts.Tenants, ops),
		auditWrites(opts.Audit, logger, ops),
		authenticate(opts.Authenticator, opts.ServiceAccountLimiter, ops),
	}
	guarded := map[string]gen.StrictHandlerFunc{}
	for name, op := range ops {
		next := gen.StrictHandlerFunc(func(c *gin.Context, _ any) (_ any, err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					// panic 的值可能含凭据或请求正文，只记录类型与调用栈用于定位。
					logger.ErrorContext(c.Request.Context(), "panic recovered", "panic_type", fmt.Sprintf("%T", recovered), "stack", string(debug.Stack()))
					err = errs.New(errs.CodeInternal, "internal error")
				}
			}()
			c.Next()
			if last := c.Errors.Last(); last != nil {
				return nil, last.Err
			}
			return nil, nil
		})
		for _, middleware := range middlewares {
			next = middleware(next, name)
		}
		guarded[op.route] = next
	}
	engine.Use(func(c *gin.Context) {
		next, ok := guarded[c.Request.Method+" "+c.FullPath()]
		if !ok {
			c.Next()
			return
		}
		if _, err := next(c, nil); err != nil && !c.Writer.Written() {
			clearResponseHeaders(c.Writer.Header())
			writeError(c, logger, errs.From(err))
		}
	}, limitBody(maxBody, limits, logger, writeError), idempotencyWrites(opts.Idempotency, opts.IdempotencyFingerprintKey, logger, ops, writeError),
		strictJSONObject[gen.ResetModelRouteGroupCooldownRequest](ops, "ResetModelRouteGroupCooldown", logger, writeError),
		strictNestedJSONObject[gen.CreateModelGatewayPolicyRequest](ops, "CreateModelGatewayPolicy", false, map[string][]string{
			"":                           {"name", "actions"},
			"conditions.time_window_utc": {"start_hour", "end_hour"},
		}, logger, writeError),
		strictNestedJSONObject[gen.UpdateModelGatewayPolicyRequest](ops, "UpdateModelGatewayPolicy", false, map[string][]string{
			"conditions.time_window_utc": {"start_hour", "end_hour"},
		}, logger, writeError),
		strictNestedJSONObject[gen.EvaluateModelGatewayPoliciesRequest](ops, "EvaluateModelGatewayPolicies", false, nil, logger, writeError),
		validateMCPDeliveryModeJSON(ops, logger, writeError))
	strict := gen.NewStrictHandlerWithOptions(api, nil, gen.StrictGinServerOptions{
		RequestErrorHandlerFunc: func(c *gin.Context, err error) {
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				writeError(c, logger, payloadTooLarge(tooLarge.Limit))
				return
			}
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, "invalid request", err))
		},
		HandlerErrorFunc: func(c *gin.Context, err error) {
			writeError(c, logger, errs.From(err))
		},
		ResponseErrorHandlerFunc: func(c *gin.Context, err error) {
			writeError(c, logger, errs.Wrap(errs.CodeInternal, "internal error", err))
		},
	})
	gen.RegisterHandlersWithOptions(engine, strict, gen.GinServerOptions{
		BaseURL: BaseURL,
		ErrorHandler: func(c *gin.Context, err error, _ int) {
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, err.Error(), err))
		},
	})
	engine.NoRoute(func(c *gin.Context) { writeError(c, logger, errs.New(errs.CodeNotFound, "route not found")) })

	// ":action" 路径在路由之前改写为内部路径（见 actionpath 包）。
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = actionpath.ToInternal(r.URL.Path)
		r.URL.RawPath = ""
		engine.ServeHTTP(w, r)
	}), nil
}

func allowedJSONFields[T any]() map[string]struct{} {
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	allowed := make(map[string]struct{}, t.NumField())
	for i := range t.NumField() {
		tag := t.Field(i).Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		allowed[name] = struct{}{}
	}
	return allowed
}

// strictJSONObject 在 HTTP 绑定边界对指定操作的 JSON 请求体执行严格对象校验：
//   - 允许省略正文（空体）或空对象 {}；
//   - 拒绝顶层非对象（如 null、数组、字面量）与尾随非空白令牌；
//   - 按结构体 T 的精确 JSON 字段名（区分大小写）拒绝未知字段与重复键，防止筛选字段拼写错误静默退化为全量重置；
//   - 拒绝任意字段的显式 JSON null（如 {"member_id": null}），防止指针字段静默解码为空筛选（D-125）。
func strictJSONObject[T any](
	ops map[string]operation,
	opName string,
	logger *slog.Logger,
	writeError func(*gin.Context, *slog.Logger, *errs.Error),
) gin.HandlerFunc {
	op, ok := ops[opName]
	if !ok {
		return func(c *gin.Context) { c.Next() }
	}
	allowed := allowedJSONFields[T]()
	return func(c *gin.Context) {
		if c.Request.Method+" "+c.FullPath() != op.route {
			c.Next()
			return
		}
		if c.Request.Body == nil {
			c.Next()
			return
		}
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				writeError(c, logger, payloadTooLarge(tooLarge.Limit))
				c.Abort()
				return
			}
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err))
			c.Abort()
			return
		}
		if len(raw) == 0 {
			c.Request.Body = io.NopCloser(bytes.NewReader(nil))
			c.Next()
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			writeError(c, logger, errs.New(errs.CodeInvalidArgument, "request body must be a JSON object"))
			c.Abort()
			return
		}
		if e := validateStrictJSONObject[T](trimmed, allowed); e != nil {
			writeError(c, logger, e)
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		c.Next()
	}
}

func validateStrictJSONObject[T any](trimmed []byte, allowed map[string]struct{}) *errs.Error {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errs.New(errs.CodeInvalidArgument, "request body must be a JSON object")
	}
	seen := make(map[string]struct{}, len(allowed))
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return errs.New(errs.CodeInvalidArgument, "invalid request body")
		}
		if _, known := allowed[key]; !known {
			return errs.New(errs.CodeInvalidArgument, "unknown field: "+key).
				WithDetails(map[string]any{"field": key})
		}
		if _, dup := seen[key]; dup {
			return errs.New(errs.CodeInvalidArgument, "duplicate field: "+key).
				WithDetails(map[string]any{"field": key})
		}
		seen[key] = struct{}{}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
		}
		if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
			return errs.New(errs.CodeInvalidArgument, key+" must not be null").
				WithDetails(map[string]any{"field": key})
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	var dst T
	typedDec := json.NewDecoder(bytes.NewReader(trimmed))
	typedDec.DisallowUnknownFields()
	if err := typedDec.Decode(&dst); err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	return nil
}

var timeType = reflect.TypeFor[time.Time]()

// strictNestedJSONObject 对指定操作的嵌套 JSON 请求体执行递归严格对象校验（D-127）：
//   - 拒绝顶层非对象、尾随令牌、各层未知字段/错误大小写/重复键、各层显式 null（含数组中的 null 元素）；
//   - 对 requiredFields 声明的路径检查必需字段是否存在（防止 Go 非指针结构体零值静默补全，例如 time_window_utc 缺省为 0）。
func strictNestedJSONObject[T any](
	ops map[string]operation,
	opName string,
	allowEmptyBody bool,
	requiredFields map[string][]string,
	logger *slog.Logger,
	writeError func(*gin.Context, *slog.Logger, *errs.Error),
) gin.HandlerFunc {
	op, ok := ops[opName]
	if !ok {
		return func(c *gin.Context) { c.Next() }
	}
	rootType := reflect.TypeFor[T]()
	if rootType.Kind() == reflect.Pointer {
		rootType = rootType.Elem()
	}
	return func(c *gin.Context) {
		if c.Request.Method+" "+c.FullPath() != op.route {
			c.Next()
			return
		}
		if c.Request.Body == nil {
			if allowEmptyBody {
				c.Next()
				return
			}
			writeError(c, logger, errs.New(errs.CodeInvalidArgument, "request body must be a JSON object"))
			c.Abort()
			return
		}
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				writeError(c, logger, payloadTooLarge(tooLarge.Limit))
				c.Abort()
				return
			}
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err))
			c.Abort()
			return
		}
		if len(raw) == 0 && allowEmptyBody {
			c.Request.Body = io.NopCloser(bytes.NewReader(nil))
			c.Next()
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			writeError(c, logger, errs.New(errs.CodeInvalidArgument, "request body must be a JSON object"))
			c.Abort()
			return
		}
		if e := validateStrictNestedJSON[T](trimmed, rootType, requiredFields); e != nil {
			writeError(c, logger, e)
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		c.Next()
	}
}

func validateStrictNestedJSON[T any](trimmed []byte, rootType reflect.Type, requiredFields map[string][]string) *errs.Error {
	if e := validateStrictJSONStruct(trimmed, rootType, "", requiredFields); e != nil {
		return e
	}
	var dst T
	typedDec := json.NewDecoder(bytes.NewReader(trimmed))
	typedDec.DisallowUnknownFields()
	if err := typedDec.Decode(&dst); err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if _, err := typedDec.Token(); !errors.Is(err, io.EOF) {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	return nil
}

func structJSONFieldTypes(t reflect.Type) map[string]reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fields := make(map[string]reflect.Type, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		fields[name] = f.Type
	}
	return fields
}

func joinFieldPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func validateStrictJSONStruct(raw []byte, structType reflect.Type, path string, requiredFields map[string][]string) *errs.Error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		if path == "" {
			return errs.New(errs.CodeInvalidArgument, "request body must be a JSON object")
		}
		return errs.New(errs.CodeInvalidArgument, path+" must be a JSON object").
			WithDetails(map[string]any{"field": path})
	}
	fields := structJSONFieldTypes(structType)
	seen := make(map[string]struct{}, len(fields))
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return errs.New(errs.CodeInvalidArgument, "invalid request body")
		}
		fieldPath := joinFieldPath(path, key)
		fieldType, known := fields[key]
		if !known {
			return errs.New(errs.CodeInvalidArgument, "unknown field: "+fieldPath).
				WithDetails(map[string]any{"field": fieldPath})
		}
		if _, dup := seen[key]; dup {
			return errs.New(errs.CodeInvalidArgument, "duplicate field: "+fieldPath).
				WithDetails(map[string]any{"field": fieldPath})
		}
		seen[key] = struct{}{}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
		}
		vTrim := bytes.TrimSpace(val)
		if bytes.Equal(vTrim, []byte("null")) {
			return errs.New(errs.CodeInvalidArgument, fieldPath+" must not be null").
				WithDetails(map[string]any{"field": fieldPath})
		}
		elemType := fieldType
		for elemType.Kind() == reflect.Pointer {
			elemType = elemType.Elem()
		}
		switch {
		case elemType.Kind() == reflect.Struct && elemType != timeType:
			if e := validateStrictJSONStruct(vTrim, elemType, fieldPath, requiredFields); e != nil {
				return e
			}
		case elemType.Kind() == reflect.Slice:
			if e := validateStrictJSONSlice(vTrim, elemType.Elem(), fieldPath, requiredFields); e != nil {
				return e
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	for _, req := range requiredFields[path] {
		if _, ok := seen[req]; !ok {
			missing := joinFieldPath(path, req)
			return errs.New(errs.CodeInvalidArgument, missing+" is required").
				WithDetails(map[string]any{"field": missing})
		}
	}
	return nil
}

func validateStrictJSONSlice(raw []byte, elemType reflect.Type, path string, requiredFields map[string][]string) *errs.Error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return errs.New(errs.CodeInvalidArgument, path+" must be a JSON array").
			WithDetails(map[string]any{"field": path})
	}
	for elemType.Kind() == reflect.Pointer {
		elemType = elemType.Elem()
	}
	for dec.More() {
		var item json.RawMessage
		if err := dec.Decode(&item); err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
		}
		iTrim := bytes.TrimSpace(item)
		if bytes.Equal(iTrim, []byte("null")) {
			return errs.New(errs.CodeInvalidArgument, path+" must not contain null").
				WithDetails(map[string]any{"field": path})
		}
		if elemType.Kind() == reflect.Struct && elemType != timeType {
			if e := validateStrictJSONStruct(iTrim, elemType, path, requiredFields); e != nil {
				return e
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != ']' {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errs.New(errs.CodeInvalidArgument, "invalid request body")
	}
	return nil
}

// validateMCPDeliveryModeJSON 在旧版与版本化 MCP 写接口的 HTTP 边界区分省略 delivery_mode 与显式 null，
// 并阻止把 delivery_mode 误写在嵌套 remote 对象内静默丢弃（D-126）。
func validateMCPDeliveryModeJSON(
	ops map[string]operation,
	logger *slog.Logger,
	writeError func(*gin.Context, *slog.Logger, *errs.Error),
) gin.HandlerFunc {
	routes := map[string]struct{}{}
	for _, name := range []string{"CreateMcpServer", "UpdateMcpServer", "UpdateMcpServerConfig"} {
		if op, ok := ops[name]; ok {
			routes[op.route] = struct{}{}
		}
	}
	return func(c *gin.Context) {
		if _, ok := routes[c.Request.Method+" "+c.FullPath()]; !ok || c.Request.Body == nil {
			c.Next()
			return
		}
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				writeError(c, logger, payloadTooLarge(tooLarge.Limit))
				c.Abort()
				return
			}
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err))
			c.Abort()
			return
		}
		if e := checkMCPDeliveryModeRawJSON(raw); e != nil {
			writeError(c, logger, e)
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		c.Next()
	}
}

func checkMCPDeliveryModeRawJSON(raw []byte) *errs.Error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil
		}
		if strings.EqualFold(key, "delivery_mode") && bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
			return errs.New(errs.CodeInvalidArgument, "delivery_mode must not be null").
				WithDetails(map[string]any{"field": "delivery_mode"})
		}
		if strings.EqualFold(key, "remote") {
			v := bytes.TrimSpace(val)
			if len(v) > 0 && v[0] == '{' && objectHasFoldKey(v, "delivery_mode") {
				return errs.New(errs.CodeInvalidArgument, "delivery_mode must be set at the top level; use /api/v1/mcp-proxy/servers for gateway mode").
					WithDetails(map[string]any{"field": "remote.delivery_mode"})
			}
		}
	}
	return nil
}

func objectHasFoldKey(obj []byte, target string) bool {
	dec := json.NewDecoder(bytes.NewReader(obj))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false
		}
		if strings.EqualFold(key, target) {
			return true
		}
	}
	return false
}

// writeLocalizedError 输出统一错误响应。message 按 Accept-Language 本地化（错误码不翻译，AGENTS.md §5）；
// 内部错误记录原因，响应中只包含通用文案。
func writeLocalizedError(c *gin.Context, logger *slog.Logger, tr *i18n.Translator, e *errs.Error) {
	status := e.Status()
	if v, ok := e.Details["retry_after_seconds"].(int); ok && v > 0 {
		c.Header("Retry-After", strconv.Itoa(v))
	}
	if status >= http.StatusInternalServerError {
		logger.ErrorContext(c.Request.Context(), "request failed", "code", e.Code, "error", e.Error())
	}
	body := e.ToBody(c.GetString("request_id"))
	if msg, ok := tr.T("error."+string(e.Code), nil, c.GetHeader("Accept-Language")); ok {
		body.Error.Message = msg
	}
	c.AbortWithStatusJSON(status, body)
}

func requestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader(requestIDHeader)
		if !validRequestID.MatchString(id) {
			var b [8]byte
			_, _ = rand.Read(b[:])
			id = hex.EncodeToString(b[:])
		}
		c.Set("request_id", id)
		c.Header(requestIDHeader, id)
		c.Request = c.Request.WithContext(logx.With(c.Request.Context(), slog.String("request_id", id)))
		c.Next()
	}
}

// clientInfo 把客户端 IP（按可信代理解析）与 User-Agent 写入 request context，供审计与会话记录使用。
func clientInfo() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request = c.Request.WithContext(clientinfo.With(c.Request.Context(),
			clientinfo.Info{IP: c.ClientIP(), UserAgent: c.Request.UserAgent(), AcceptLanguage: c.GetHeader("Accept-Language")}))
		c.Next()
	}
}

func accessLog(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		// 只记录路径，不记录查询串，避免泄露其中的凭据（需求文档 §7.6）。
		logger.InfoContext(c.Request.Context(), "http request",
			"method", c.Request.Method, "path", c.Request.URL.Path,
			"status", c.Writer.Status(), "duration_ms", time.Since(start).Milliseconds(),
			"bytes", c.Writer.Size())
	}
}

func recovery(logger *slog.Logger, writeError func(*gin.Context, *slog.Logger, *errs.Error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if p := recover(); p != nil {
				logger.ErrorContext(c.Request.Context(), "panic recovered", "panic_type", fmt.Sprintf("%T", p))
				writeError(c, logger, errs.New(errs.CodeInternal, "internal error"))
			}
		}()
		c.Next()
	}
}

// limitBody 按匹配路由应用契约声明的 x-max-body-bytes，未声明时使用默认上限。
// Content-Length 超限时直接拒绝，其余情况在读取时截断并将解码错误映射为 413。
func limitBody(def int64, perRoute map[string]int64, logger *slog.Logger, writeError func(*gin.Context, *slog.Logger, *errs.Error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit := def
		if n, ok := perRoute[c.Request.Method+" "+c.FullPath()]; ok {
			limit = n
		}
		if c.Request.ContentLength > limit {
			writeError(c, logger, payloadTooLarge(limit))
			c.Abort()
			return
		}
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

func payloadTooLarge(limit int64) *errs.Error {
	return errs.New(errs.CodePayloadTooLarge, "request body too large").WithDetails(map[string]any{"limit_bytes": limit})
}
