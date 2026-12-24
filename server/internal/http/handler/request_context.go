package handler

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

// external: Gin reuses its context after ServeHTTP, so asynchronous work needs the underlying request context.
func requestContext(ctx context.Context) context.Context {
	if c, ok := ctx.(*gin.Context); ok {
		return c.Request.Context()
	}
	return ctx
}

// external: Gin pools contexts, and the generated adapter writes responses on the original writer.
func IsolateRequestContext(next gen.StrictHandlerFunc, _ string) gen.StrictHandlerFunc {
	return func(c *gin.Context, request any) (any, error) {
		return next(c.Copy(), request)
	}
}
