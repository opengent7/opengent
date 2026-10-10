// Package http 组装控制面的 HTTP 处理链：路径改写、中间件、生成的路由与统一错误格式。
package http

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/http/actionpath"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
)

// BaseURL 是平台 API 前缀（需求文档 §15.1）。
const BaseURL = "/api/v1"

const requestIDHeader = "X-Request-Id"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// NewHandler 返回控制面的 http.Handler。
func NewHandler(logger *slog.Logger, api gen.StrictServerInterface) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.ContextWithFallback = true // 让 *gin.Context 透传 request context 中的日志字段
	engine.Use(requestID(), accessLog(logger), recovery(logger))

	strict := gen.NewStrictHandlerWithOptions(api, nil, gen.StrictGinServerOptions{
		RequestErrorHandlerFunc: func(c *gin.Context, err error) {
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
	})
}

// writeError 输出统一错误响应。内部错误记录原因，响应中只包含通用文案。
func writeError(c *gin.Context, logger *slog.Logger, e *errs.Error) {
	status := e.Status()
	if status >= http.StatusInternalServerError {
		logger.ErrorContext(c.Request.Context(), "request failed", "code", e.Code, "error", e.Error())
	}
	c.AbortWithStatusJSON(status, e.ToBody(c.GetString("request_id")))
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

func recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if p := recover(); p != nil {
				logger.ErrorContext(c.Request.Context(), "panic recovered", "panic", p)
				writeError(c, logger, errs.New(errs.CodeInternal, "internal error"))
			}
		}()
		c.Next()
	}
}
