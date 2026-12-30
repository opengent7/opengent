package http

import (
	"io"
	"log/slog"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
)

func BenchmarkLoadSpecMetadata_Before_ParseOpenAPI(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		meta, err := loadSpecMetadataFromSpec()
		if err != nil || len(meta.ops) == 0 || len(meta.limits) == 0 {
			b.Fatalf("loadSpecMetadataFromSpec: %v", err)
		}
	}
}

func BenchmarkLoadSpecMetadata_After_Precompiled(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		ops, err := loadOperations()
		if err != nil || len(ops) == 0 {
			b.Fatalf("loadOperations: %v", err)
		}
		limits, err := bodyLimits()
		if err != nil || len(limits) == 0 {
			b.Fatalf("bodyLimits: %v", err)
		}
	}
}

func BenchmarkStartup_Before_ParseOpenAPIAndNewHandler(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tr := i18n.MustNew()
	api := &handler.API{}
	opts := Options{Translator: tr}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		meta, err := loadSpecMetadataFromSpec()
		if err != nil {
			b.Fatalf("loadSpecMetadataFromSpec: %v", err)
		}
		h, err := newHandlerWithMetadata(logger, api, opts, meta.ops, meta.limits)
		if err != nil || h == nil {
			b.Fatalf("newHandlerWithMetadata: %v", err)
		}
	}
}

func BenchmarkStartup_After_PrecompiledNewHandler(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tr := i18n.MustNew()
	api := &handler.API{}
	opts := Options{Translator: tr}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		h, err := NewHandler(logger, api, opts)
		if err != nil || h == nil {
			b.Fatalf("NewHandler: %v", err)
		}
	}
}
