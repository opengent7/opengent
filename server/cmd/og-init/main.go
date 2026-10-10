// Command og-init：实例内 init 进程。
package main

import (
	"log/slog"
	"os"

	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", "component", "og-init", "version", version.Version, "commit", version.Commit)
}
