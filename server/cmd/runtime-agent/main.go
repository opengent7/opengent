// Command runtime-agent：实例内伴随进程。
package main

import (
	"log/slog"
	"os"

	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", "component", "runtime-agent", "version", version.Version, "commit", version.Commit)
}
