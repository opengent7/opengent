// Command operator：K8s / K3s Operator。
package main

import (
	"log/slog"
	"os"

	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", "component", "operator", "version", version.Version, "commit", version.Commit)
}
