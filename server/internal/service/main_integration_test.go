//go:build integration

package service

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"testing"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

var sharedPGPool = storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
	return store.Migrate(ctx, dbURL, slog.New(slog.DiscardHandler))
})

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		os.Exit(m.Run())
	}
	code := m.Run()
	sharedPGPool.Close()
	os.Exit(code)
}
