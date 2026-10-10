// Command server：控制面 API 与生命周期控制器。
package main

import (
	"log/slog"
	"os"

	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", "component", "server", "version", version.Version, "commit", version.Commit)
}
