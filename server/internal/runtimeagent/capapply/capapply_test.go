package capapply

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type noRunner struct{}

func (noRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (noRunner) Has(string) bool                                        { return false }

type blockingRunner struct {
	calls []string
}

func (r *blockingRunner) Run(ctx context.Context, name string, _ ...string) ([]byte, error) {
	r.calls = append(r.calls, name)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (*blockingRunner) Has(string) bool { return true }

func TestApplyReportsAdapterFailures(t *testing.T) {
	home := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(home, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Apply(context.Background(), home, capsync.Plan{}, noRunner{})
	if len(report.Failures) != 2 {
		t.Fatalf("both adapters must report failed desired state, got %v", report.Failures)
	}
}

func TestApplyReportsTimeoutAndSkipsRemainingAdapters(t *testing.T) {
	home := t.TempDir()
	if err := capsync.SavePluginState(capsync.Env{Home: home}, "claude-plugins.json", capsync.PluginState{
		Registered: true, Installed: map[string]string{"old": "1.0.0"},
	}); err != nil {
		t.Fatal(err)
	}
	runner := &blockingRunner{}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	report := Apply(ctx, home, capsync.Plan{CodexProvider: &capsync.CodexProvider{
		Model: "gpt-test", BaseURL: "https://model.example.com/v1", EnvKey: "OPENAI_API_KEY",
	}}, runner)
	if len(runner.calls) != 1 || runner.calls[0] != "claude" {
		t.Fatalf("deadline must stop before the next adapter, calls=%v", runner.calls)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("deadline must prevent the next adapter from changing Codex config: %v", err)
	}
	if failures := strings.Join(report.Failures, "\n"); !strings.Contains(failures, context.DeadlineExceeded.Error()) {
		t.Fatalf("deadline must be returned in the report: %v", report.Failures)
	}
}
