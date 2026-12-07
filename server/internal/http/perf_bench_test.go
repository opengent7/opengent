package http

import (
	"io"
	"log/slog"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/handler"
)

func BenchmarkNewHandler(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	api := &handler.API{}
	for b.Loop() {
		h, err := NewHandler(logger, api, Options{})
		if err != nil || h == nil {
			b.Fatalf("NewHandler: %v", err)
		}
	}
}
