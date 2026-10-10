// Command node：Node Agent（Docker / SSH 主机）。
package main

import (
	"log/slog"
	"os"

	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", "component", "node", "version", version.Version, "commit", version.Commit)
}
