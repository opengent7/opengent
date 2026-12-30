package http

import (
	"bytes"
	"context"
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
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/actionpath"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/http/opmeta"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
)

const BaseURL = opmeta.BaseURL

const requestIDHeader = "X-Request-Id"

const (
	contentAccessHeader       = "X-OpenGent-Content-Access"
	contentAccessSupportValue = "1"
	contentAccessOpID         = "getInstanceContentAccess"
	contentAccessContextKey   = "opengent.content_access_op"
)

func setContentAccessHeaders(h http.Header) {
	h.Set(contentAccessHeader, contentAccessSupportValue)
	h.Set("Cache-Control", "no-store")
}

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

type Options struct {
	Authenticator             Authenticator
	ServiceAccountLimiter     RateLimiter
	Tenants                   TenantResolver
	Audit                     FailureRecorder
	Idempotency               IdempotencyStore
	IdempotencyFingerprintKey []byte
	Translator                *i18n.Translator
	TrustedProxies            []string
	MaxBodyBytes              int64
}

const DefaultMaxBodyBytes = 1 << 20

var defaultTranslator = sync.OnceValue(i18n.MustNew)

func NewHandler(logger *slog.Logger, api gen.StrictServerInterface, opts Options) (http.Handler, error) {
	limits, err := bodyLimits()
	if err != nil {
		return nil, err
	}
	ops, err := loadOperations()
	if err != nil {
		return nil, err
	}
	return newHandlerWithMetadata(logger, api, opts, ops, limits)
}

func newHandlerWithMetadata(
	logger *slog.Logger,
	api gen.StrictServerInterface,
	opts Options,
	ops map[string]operation,
	limits map[string]int64,
) (http.Handler, error) {
	gin.SetMode(gin.ReleaseMode)
	tr := opts.Translator
	if tr == nil {
		tr = defaultTranslator()
	}
	writeError := func(c *gin.Context, logger *slog.Logger, e *errs.Error) {
		if c.GetBool(contentAccessContextKey) {
			setContentAccessHeaders(c.Writer.Header())
		}
		_ = c.Error(e)
		writeLocalizedError(c, logger, tr, e)
	}
	engine := gin.New()
	engine.ContextWithFallback = true
	if err := engine.SetTrustedProxies(opts.TrustedProxies); err != nil {
		return nil, fmt.Errorf("trusted proxies: %w", err)
	}
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	engine.Use(requestID(), clientInfo(), accessLog(logger), recovery(logger, writeError), gzipJSON())
	middlewares := []gen.StrictMiddlewareFunc{
		resolveTenant(opts.Tenants, ops),
		auditWrites(opts.Audit, logger, ops),
		authenticate(opts.Authenticator, opts.ServiceAccountLimiter, ops, opts.Tenants != nil),
	}
	guarded := map[string]gen.StrictHandlerFunc{}
	guardedOps := map[string]operation{}
	for name, op := range ops {
		next := gen.StrictHandlerFunc(func(c *gin.Context, _ any) (_ any, err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					if recovered == http.ErrAbortHandler {
						panic(http.ErrAbortHandler)
					}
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
		guardedOps[op.route] = op
	}
	engine.Use(func(c *gin.Context) {
		const versionHeader = "X-OpenGent-Client-Version"
		if versions := c.Request.Header.Values(versionHeader); len(versions) > 1 {
			c.Request.Header.Set(versionHeader, strings.Join(versions, ","))
		}
		routeKey := c.Request.Method + " " + c.FullPath()
		next, ok := guarded[routeKey]
		if !ok {
			c.Next()
			return
		}
		if guardedOps[routeKey].id == contentAccessOpID {
			c.Set(contentAccessContextKey, true)
			setContentAccessHeaders(c.Writer.Header())
		}
		if _, err := next(c, nil); err != nil && !c.Writer.Written() {
			clearResponseHeaders(c.Writer.Header())
			if c.GetBool(contentAccessContextKey) {
				setContentAccessHeaders(c.Writer.Header())
			}
			writeError(c, logger, errs.From(err))
		}
	}, limitBody(maxBody, limits, logger, writeError),
		guardRawWrites(guardedOps, logger, writeError),
		idempotencyWrites(opts.Idempotency, opts.IdempotencyFingerprintKey, logger, ops, writeError),
		strictNestedJSONObject[gen.ResetModelRouteGroupCooldownRequest](ops, "ResetModelRouteGroupCooldown", true, nil, logger, writeError),
		strictNestedJSONObject[gen.CreateModelGatewayPolicyRequest](ops, "CreateModelGatewayPolicy", false, map[string][]string{
			"":                           {"name", "actions"},
			"conditions.time_window_utc": {"start_hour", "end_hour"},
		}, logger, writeError),
		strictNestedJSONObject[gen.UpdateModelGatewayPolicyRequest](ops, "UpdateModelGatewayPolicy", false, map[string][]string{
			"conditions.time_window_utc": {"start_hour", "end_hour"},
		}, logger, writeError),
		strictNestedJSONObject[gen.EvaluateModelGatewayPoliciesRequest](ops, "EvaluateModelGatewayPolicies", false, nil, logger, writeError),
		validateMCPDeliveryModeJSON(ops, logger, writeError))
	strict := gen.NewStrictHandlerWithOptions(api, []gen.StrictMiddlewareFunc{handler.IsolateRequestContext}, gen.StrictGinServerOptions{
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
			if c.Writer.Written() {
				logger.ErrorContext(c.Request.Context(), "streaming response failed",
					"method", c.Request.Method,
					"path", c.Request.URL.Path,
					"cause", safeCauseDiagnostic(err),
				)
				c.Abort()
				if c.Request.Context().Value(http.ServerContextKey) != nil {
					panic(http.ErrAbortHandler)
				}
				return
			}
			writeError(c, logger, errs.Wrap(errs.CodeInternal, "internal error", err))
		},
	})
	engine.GET(BaseURL+"/livez", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	gen.RegisterHandlersWithOptions(engine, strict, gen.GinServerOptions{
		BaseURL: BaseURL,
		ErrorHandler: func(c *gin.Context, err error, _ int) {
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, err.Error(), err))
		},
	})
	engine.NoRoute(func(c *gin.Context) { writeError(c, logger, errs.New(errs.CodeNotFound, "route not found")) })

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = actionpath.ToInternal(r.URL.Path)
		r.URL.RawPath = ""
		engine.ServeHTTP(w, r)
	}), nil
}

func readRequestBody(
	c *gin.Context,
	logger *slog.Logger,
	writeError func(*gin.Context, *slog.Logger, *errs.Error),
) ([]byte, bool) {
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			writeError(c, logger, payloadTooLarge(tooLarge.Limit))
		} else {
			writeError(c, logger, errs.Wrap(errs.CodeInvalidArgument, "invalid request body", err))
		}
		c.Abort()
		return nil, false
	}
	return raw, true
}

func auditResourceID(c *gin.Context, op operation, userID, tenantID string) string {
	resourceID := c.Param(op.resourceParam)
	if resourceID == "" && op.resourceType == "user" && strings.HasPrefix(c.FullPath(), BaseURL+"/me") {
		resourceID = userID
	}
	if op.resourceParam == "tenant" && tenantID != "" {
		resourceID = tenantID
	}
	return resourceID
}

var timeType = reflect.TypeFor[time.Time]()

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
		raw, ok := readRequestBody(c, logger, writeError)
		if !ok {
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

func guardRawWrites(routes map[string]operation, logger *slog.Logger, writeError func(*gin.Context, *slog.Logger, *errs.Error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		op := routes[c.Request.Method+" "+c.FullPath()].id
		switch op {
		case "createRuntime", "registerRuntimeFromImage", "setInstanceAgentVersions", "createTarget", "checkSandboxDriver", "updateTarget", "setTargetSandboxCredential", "updateSandboxDriverSettings":
		default:
			c.Next()
			return
		}
		if c.Request.Body == nil {
			writeError(c, logger, invalidRawWrite(op, "body"))
			c.Abort()
			return
		}
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				writeError(c, logger, payloadTooLarge(tooLarge.Limit))
			} else {
				writeError(c, logger, invalidRawWrite(op, "body"))
			}
			c.Abort()
			return
		}
		if e := validateRawWriteJSON(op, raw); e != nil {
			writeError(c, logger, e)
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		c.Next()
	}
}

var writeObjectKey = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func invalidRawWrite(operation, field string) *errs.Error {
	if operation == "createRuntime" || operation == "registerRuntimeFromImage" {
		return errs.New(errs.CodeInvalidArgument, "invalid or ambiguous runtime input").WithDetails(map[string]any{"field": field})
	}
	if operation == "setInstanceAgentVersions" {
		return errs.New(errs.CodeInvalidArgument, "invalid or ambiguous agent version input").WithDetails(map[string]any{"field": field})
	}
	return invalidSandboxWrite(field)
}

func invalidSandboxWrite(field string) *errs.Error {
	return errs.New(errs.CodeInvalidArgument, "invalid or ambiguous sandbox input").WithDetails(map[string]any{"field": field})
}

func uniqueWriteObject(raw []byte) (map[string]json.RawMessage, bool) {
	return domain.UniqueJSONObject(raw, writeObjectKey)
}

func validateRawWriteJSON(operation string, raw []byte) *errs.Error {
	root, ok := uniqueWriteObject(raw)
	if !ok {
		return invalidRawWrite(operation, "body")
	}
	if operation == "createRuntime" || operation == "registerRuntimeFromImage" {
		if constraints := root["agent_constraints"]; constraints != nil && !validStringMap(constraints, nil) {
			return invalidRawWrite(operation, "agent_constraints")
		}
		if rawManifest := root["manifest"]; rawManifest != nil && operation == "registerRuntimeFromImage" {
			manifest, err := domain.ParseRuntimeManifestJSON(rawManifest)
			if err != nil || !manifest.FeaturesKnown {
				return invalidRawWrite(operation, "manifest")
			}
		}
		return nil
	}
	if operation == "setInstanceAgentVersions" {
		return validateAgentVersionsJSON(root)
	}
	if operation == "updateSandboxDriverSettings" {
		return validateDriverSettingsJSON(root)
	}
	driver, rev := root["expected_driver"], root["if_configuration_revision"]
	if driver != nil || rev != nil {
		var name string
		var revision *int64
		if (operation != "setTargetSandboxCredential" && operation != "updateTarget") || json.Unmarshal(driver, &name) != nil || !domain.ValidSandboxDriverKey(name) || json.Unmarshal(rev, &revision) != nil || revision == nil || *revision < 0 {
			return invalidSandboxWrite("expected_driver")
		}
	}
	for _, field := range []string{"sandbox_credential", "credential"} {
		if value := root[field]; value != nil && string(value) != "null" {
			credential, ok := uniqueWriteObject(value)
			if !ok || credential["expected_driver"] != nil || credential["if_configuration_revision"] != nil {
				return invalidSandboxWrite(field)
			}
		}
	}
	if value := root["sandbox_settings"]; value != nil && string(value) != "null" {
		if _, ok := uniqueWriteObject(value); !ok {
			return invalidSandboxWrite("sandbox_settings")
		}
	}
	sb := root["sandbox"]
	if sb == nil || string(sb) == "null" {
		return nil
	}
	config, ok := uniqueWriteObject(sb)
	if !ok || config["expected_driver"] != nil || config["if_configuration_revision"] != nil {
		return invalidSandboxWrite("sandbox")
	}
	if settings := config["settings"]; settings != nil && string(settings) != "null" {
		if _, ok := uniqueWriteObject(settings); !ok {
			return invalidSandboxWrite("sandbox.settings")
		}
	}
	for _, field := range []string{"options", "extra_options"} {
		value := config[field]
		if value == nil || string(value) == "null" {
			continue
		}
		options, ok := uniqueWriteObject(value)
		if !ok {
			return invalidSandboxWrite("sandbox." + field)
		}
		for key, v := range options {
			if field == "options" && key != "team_id" && key != "project_id" && key != "region" && key != domain.SandboxOptionSessionCap {
				return invalidSandboxWrite("sandbox.options")
			}
			if v[0] != '"' {
				return invalidSandboxWrite("sandbox." + field)
			}
		}
	}
	return nil
}

func validStringMap(raw []byte, keyPattern *regexp.Regexp) bool {
	values, ok := domain.UniqueJSONObject(raw, keyPattern)
	if !ok {
		return false
	}
	for _, value := range values {
		if value[0] != '"' {
			return false
		}
	}
	return true
}

func validateAgentVersionsJSON(root map[string]json.RawMessage) *errs.Error {
	const op = "setInstanceAgentVersions"
	if root["agent_versions"] == nil {
		return invalidRawWrite(op, "agent_versions")
	}
	for field, raw := range root {
		if field != "agent_versions" && field != "expected_agent_versions" {
			return invalidRawWrite(op, "body")
		}
		if !validStringMap(raw, writeObjectKey) {
			return invalidRawWrite(op, field)
		}
	}
	return nil
}

func validateDriverSettingsJSON(root map[string]json.RawMessage) *errs.Error {
	var hidden []string
	if json.Unmarshal(root["hidden_drivers"], &hidden) != nil || hidden == nil {
		return invalidSandboxWrite("hidden_drivers")
	}
	rev, changes := root["if_revision"], root["extension_changes"]
	if rev != nil || changes != nil {
		var revision *int64
		if json.Unmarshal(rev, &revision) != nil || revision == nil || *revision < 0 {
			return invalidSandboxWrite("if_revision")
		}
	}
	if changes != nil {
		patch, ok := uniqueWriteObject(changes)
		if !ok {
			return invalidSandboxWrite("extension_changes")
		}
		for key, value := range patch {
			if !domain.ValidSandboxDriverKey(key) || (string(value) != "true" && string(value) != "false") {
				return invalidSandboxWrite("extension_changes")
			}
		}
	}
	return nil
}

func validateMCPDeliveryModeJSON(
	ops map[string]operation,
	logger *slog.Logger,
	writeError func(*gin.Context, *slog.Logger, *errs.Error),
) gin.HandlerFunc {
	routes := map[string]struct{}{}
	for _, name := range []string{"CreateMcpServer", "UpdateMcpServer", "UpdateMcpServerConfig", "CreateGatewayMcpServer", "UpdateGatewayMcpServer"} {
		if op, ok := ops[name]; ok {
			routes[op.route] = struct{}{}
		}
	}
	return func(c *gin.Context) {
		if _, ok := routes[c.Request.Method+" "+c.FullPath()]; !ok || c.Request.Body == nil {
			c.Next()
			return
		}
		raw, ok := readRequestBody(c, logger, writeError)
		if !ok {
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

func safeCauseDiagnostic(cause error) string {
	if cause == nil {
		return ""
	}
	switch {
	case errors.Is(cause, context.Canceled):
		return "context.canceled"
	case errors.Is(cause, context.DeadlineExceeded):
		return "context.deadline_exceeded"
	case errors.Is(cause, io.EOF):
		return "io.eof"
	case errors.Is(cause, io.ErrUnexpectedEOF):
		return "io.unexpected_eof"
	}
	var sqlErr interface{ SQLState() string }
	if errors.As(cause, &sqlErr) {
		if state := sqlErr.SQLState(); state != "" {
			return "sqlstate:" + state
		}
	}
	root := cause
	for {
		inner := errors.Unwrap(root)
		if inner == nil {
			break
		}
		root = inner
	}
	return fmt.Sprintf("%T", root)
}

func writeLocalizedError(c *gin.Context, logger *slog.Logger, tr *i18n.Translator, e *errs.Error) {
	if c.Writer.Written() {
		c.Abort()
		return
	}
	status := e.Status()
	if v, ok := e.Details["retry_after_seconds"].(int); ok && v > 0 {
		c.Header("Retry-After", strconv.Itoa(v))
	}
	reqID := c.GetString("request_id")
	if status >= http.StatusInternalServerError {
		attrs := []any{
			"code", e.Code,
			"status", status,
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
		}
		if reqID != "" {
			attrs = append(attrs, "request_id", reqID)
		}
		if diag := safeCauseDiagnostic(e.Unwrap()); diag != "" {
			attrs = append(attrs, "cause", diag)
		}
		logger.ErrorContext(c.Request.Context(), "request failed", attrs...)
	}
	body := e.ToBody(reqID)
	lang := c.GetHeader("Accept-Language")
	if msg, ok := tr.T("error."+string(e.Code), nil, lang); ok {
		body.Error.Message = msg
	} else if fallback, ok := tr.T("error."+string(errs.CodeInternal), nil, lang); ok {
		body.Error.Message = fallback
	} else {
		body.Error.Message = "request failed"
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

func clientInfo() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := clientinfo.With(c.Request.Context(),
			clientinfo.Info{IP: c.ClientIP(), UserAgent: c.Request.UserAgent(), AcceptLanguage: c.GetHeader("Accept-Language")})
		if binding, err := c.Cookie("__Host-og_sso"); err == nil && binding != "" {
			ctx = clientinfo.WithSSOBindingCookie(ctx, binding)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func accessLogLevel(status int) slog.Level {
	if status >= http.StatusInternalServerError {
		return slog.LevelWarn
	}
	if status >= http.StatusBadRequest {
		return slog.LevelInfo
	}
	return slog.LevelDebug
}

func accessLog(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		status := c.Writer.Status()
		level := accessLogLevel(status)
		ctx := c.Request.Context()
		if logger == nil || !logger.Enabled(ctx, level) {
			return
		}
		logger.LogAttrs(ctx, level, "http request",
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
			slog.Int("status", status),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			slog.Int("bytes", c.Writer.Size()),
		)
	}
}

func recovery(logger *slog.Logger, writeError func(*gin.Context, *slog.Logger, *errs.Error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(http.ErrAbortHandler)
				}
				logger.ErrorContext(c.Request.Context(), "panic recovered", "panic_type", fmt.Sprintf("%T", p))
				if !c.Writer.Written() {
					writeError(c, logger, errs.New(errs.CodeInternal, "internal error"))
				}
			}
		}()
		c.Next()
	}
}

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
