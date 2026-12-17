//go:build integration

package test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

const fullRuntimeOverlayImageTag = "opengent-test-full-runtime-overlay:latest"

// discoverFullRuntimeImage returns an explicitly configured OPENGENT_FULL_RUNTIME_IMAGE or the
// newest locally cached full OpenGent Runtime image containing real claude/codex/opencode/pi/t3
// binaries for the current Docker daemon architecture. Returns "" when no full image is cached.
func discoverFullRuntimeImage(t *testing.T, cli *dockerclient.Client, goarch string) string {
	t.Helper()
	if explicit := strings.TrimSpace(os.Getenv("OPENGENT_FULL_RUNTIME_IMAGE")); explicit != "" {
		return explicit
	}
	out, err := exec.Command("docker", "images", "--format", "{{.Repository}}:{{.Tag}}").Output()
	if err != nil {
		return ""
	}
	wantArch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[goarch]
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		ref := strings.TrimSpace(line)
		if ref == "" || strings.Contains(ref, "<none>") || ref == fullRuntimeOverlayImageTag {
			continue
		}
		if !strings.Contains(ref, "/opengent/runtime:") && !strings.HasPrefix(ref, "opengent/runtime:") {
			continue
		}
		insp, ierr := cli.ImageInspect(context.Background(), ref)
		if ierr != nil || insp.Architecture != goarch {
			continue
		}
		probe := exec.Command("docker", "run", "--rm", "--network", "none", "--entrypoint", "/bin/sh", ref, "-c",
			`[ "$(uname -m)" = "`+wantArch+`" ] && [ -x /usr/local/bin/claude ] && [ -x /usr/local/bin/codex ] && [ -x /usr/local/bin/opencode ] && [ -x /usr/local/bin/pi ] && [ -x /usr/local/bin/t3 ] && [ -x /usr/bin/python3 ] && [ -x /usr/bin/git ]`) //nolint:gosec // ref comes from local docker images list
		if probe.Run() == nil {
			return ref
		}
	}
	return ""
}

// buildFullRuntimeOverlayImage overlays freshly compiled og-init, runtime-agent, and all current
// runtime/bin/* scripts onto a real full Runtime image while preserving the real vendor CLI
// binaries (claude, codex, opencode, pi) and t3 untouched.
func buildFullRuntimeOverlayImage(t *testing.T, cli *dockerclient.Client, baseImage, goarch string) string {
	t.Helper()
	dir := t.TempDir()
	for name, pkg := range map[string]string{
		"og-init":       "./cmd/og-init",
		"runtime-agent": "./cmd/runtime-agent",
	} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, name), pkg) //nolint:gosec // fixed build targets
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+goarch, "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}

	runtimeBinDir, err := filepath.Abs(filepath.Join("..", "..", "runtime", "bin"))
	require.NoError(t, err)
	entries, err := os.ReadDir(runtimeBinDir)
	require.NoError(t, err)

	dockerfile := fmt.Sprintf(`FROM %s
COPY og-init runtime-agent /opt/opengent/runtime/
COPY bin/ /opt/opengent/bin/
RUN chmod 0755 /opt/opengent/runtime/og-init /opt/opengent/runtime/runtime-agent /opt/opengent/bin/*
`, baseImage)

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, data []byte, mode int64) {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data))}))
		_, werr := tw.Write(data)
		require.NoError(t, werr)
	}
	add("Dockerfile", []byte(dockerfile), 0o644)
	for _, name := range []string{"og-init", "runtime-agent"} {
		b, rerr := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // test-owned temp dir
		require.NoError(t, rerr)
		add(name, b, 0o755)
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(runtimeBinDir, ent.Name())) //nolint:gosec // repo runtime/bin scripts
		require.NoError(t, rerr)
		add("bin/"+ent.Name(), b, 0o755)
	}
	require.NoError(t, tw.Close())

	resp, err := cli.ImageBuild(context.Background(), &buf, dockerclient.ImageBuildOptions{
		Tags:   []string{fullRuntimeOverlayImageTag},
		Remove: true,
	})
	require.NoError(t, err)
	out, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if bytes.Contains(out, []byte(`"error"`)) {
		t.Fatalf("overlay image build failed: %s", string(out))
	}
	t.Cleanup(func() {
		_, _ = cli.ImageRemove(context.Background(), fullRuntimeOverlayImageTag, dockerclient.ImageRemoveOptions{Force: true})
	})
	return pushToLocalRegistry(t, fullRuntimeOverlayImageTag)
}

// startLocalHTTPGitSeedRepo creates a real git repository served over dumb HTTP on the Docker
// bridge gateway so og-eval-seed inside hardened containers clones and verifies a real commit SHA.
func startLocalHTTPGitSeedRepo(t *testing.T) (seedRef, commitSHA string) {
	t.Helper()
	work := t.TempDir()
	serveRoot := t.TempDir()
	bare := filepath.Join(serveRoot, "seed.git")

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...) //nolint:gosec // fixed git commands in test temp dir
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=OpenGent Eval", "GIT_AUTHOR_EMAIL=eval@opengent.test",
			"GIT_COMMITTER_NAME=OpenGent Eval", "GIT_COMMITTER_EMAIL=eval@opengent.test",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit(work, "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(work, "app.txt"), []byte("BROKEN_SEED_VALUE\n"), 0o600))
	runGit(work, "add", "app.txt")
	runGit(work, "commit", "-m", "initial eval seed")
	commitSHA = runGit(work, "rev-parse", "HEAD")

	runGit(serveRoot, "clone", "--bare", work, bare)
	runGit(bare, "update-server-info")

	listenAddr, publicAddr := reachableFromContainers(t)
	lis, err := net.Listen("tcp", listenAddr)
	require.NoError(t, err)
	srv := &http.Server{Handler: http.FileServer(http.Dir(serveRoot)), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })

	return fmt.Sprintf("http://%s/seed.git@%s", publicAddr, commitSHA), commitSHA
}

type multiProtoUpstreamStats struct {
	mu             sync.Mutex
	anthropicCalls int
	responsesCalls int
	chatCalls      int
	loopTurn       int
}

func startMultiProtocolFakeUpstream(t *testing.T, upstreamSecret string) (*httptest.Server, *multiProtoUpstreamStats) {
	t.Helper()
	st := &multiProtoUpstreamStats{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		bodyStr := string(bodyBytes)
		var req map[string]any
		_ = json.Unmarshal(bodyBytes, &req)
		model, _ := req["model"].(string)
		if model == "" {
			model = "eval-model"
		}
		stream, _ := req["stream"].(bool)

		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/messages"):
			st.mu.Lock()
			st.anthropicCalls++
			st.mu.Unlock()
			reply := "CLAUDE_REAL_CLI_OK secret=" + upstreamSecret
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				events := []struct {
					name string
					data any
				}{
					{"message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_eval_1", "type": "message", "role": "assistant", "content": []any{}, "model": model, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 14, "output_tokens": 1}}}},
					{"content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}},
					{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": reply}}},
					{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
					{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 6}}},
					{"message_stop", map[string]any{"type": "message_stop"}},
				}
				for _, ev := range events {
					b, _ := json.Marshal(ev.data)
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, string(b))
				}
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_eval_1", "type": "message", "role": "assistant", "model": model, "stop_reason": "end_turn",
				"content": []any{map[string]any{"type": "text", "text": reply}},
				"usage":   map[string]any{"input_tokens": 14, "output_tokens": 6},
			})

		case strings.HasSuffix(r.URL.Path, "/v1/responses"):
			st.mu.Lock()
			st.responsesCalls++
			st.mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			reply := "CODEX_REAL_CLI_OK"
			respObj := map[string]any{
				"id": "resp_eval_1", "object": "response", "status": "completed", "model": model,
				"output": []any{map[string]any{
					"type": "message", "id": "msg_r_1", "status": "completed", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": reply, "annotations": []any{}}},
				}},
				"usage": map[string]any{"input_tokens": 16, "output_tokens": 7, "total_tokens": 23},
			}
			events := []struct {
				name string
				data any
			}{
				{"response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_eval_1", "object": "response", "status": "in_progress", "model": model, "output": []any{}}}},
				{"response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "message", "id": "msg_r_1", "status": "in_progress", "role": "assistant", "content": []any{}}}},
				{"response.content_part.added", map[string]any{"type": "response.content_part.added", "item_id": "msg_r_1", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}},
				{"response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_r_1", "output_index": 0, "content_index": 0, "delta": reply}},
				{"response.output_text.done", map[string]any{"type": "response.output_text.done", "item_id": "msg_r_1", "output_index": 0, "content_index": 0, "text": reply}},
				{"response.content_part.done", map[string]any{"type": "response.content_part.done", "item_id": "msg_r_1", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": reply, "annotations": []any{}}}},
				{"response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"type": "message", "id": "msg_r_1", "status": "completed", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": reply, "annotations": []any{}}}}}},
				{"response.completed", map[string]any{"type": "response.completed", "response": respObj}},
			}
			for _, ev := range events {
				b, _ := json.Marshal(ev.data)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, string(b))
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}

		default: // OpenAI Chat Completions (/v1/chat/completions)
			st.mu.Lock()
			st.chatCalls++
			isLoop := !stream && strings.Contains(bodyStr, "DOCKER_CODING_LOOP_TASK")
			var turn int
			if isLoop {
				st.loopTurn++
				turn = st.loopTurn
			}
			st.mu.Unlock()

			if isLoop {
				w.Header().Set("Content-Type", "application/json")
				switch turn {
				case 1:
					_, _ = io.WriteString(w, `{"id":"chat-loop-1","object":"chat.completion","model":"`+model+`","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"app.txt\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":15,"completion_tokens":5,"total_tokens":20}}`)
				case 2:
					_, _ = io.WriteString(w, `{"id":"chat-loop-2","object":"chat.completion","model":"`+model+`","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_2","type":"function","function":{"name":"edit_file","arguments":"{\"path\":\"app.txt\",\"old_text\":\"BROKEN_SEED_VALUE\",\"new_text\":\"FIXED_BY_LOOP_IN_DOCKER\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":18,"completion_tokens":8,"total_tokens":26}}`)
				default:
					_, _ = io.WriteString(w, `{"id":"chat-loop-3","object":"chat.completion","model":"`+model+`","choices":[{"index":0,"message":{"role":"assistant","content":"DONE_LOOP secret=`+upstreamSecret+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":6,"total_tokens":26}}`)
				}
				return
			}

			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				chunks := []any{
					map[string]any{"id": "chatcmpl-real-1", "object": "chat.completion.chunk", "created": 1, "model": model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "CHAT_REAL_CLI_OK"}, "finish_reason": nil}}},
					map[string]any{"id": "chatcmpl-real-1", "object": "chat.completion.chunk", "created": 1, "model": model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 11, "completion_tokens": 4, "total_tokens": 15}},
				}
				for _, ch := range chunks {
					b, _ := json.Marshal(ch)
					_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
				}
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-real-1", "object": "chat.completion", "created": 1, "model": model,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "CHAT_REAL_CLI_OK"}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 11, "completion_tokens": 4, "total_tokens": 15},
			})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

// TestEvalFullRuntimeRealCLIDriversAndGateBEndToEnd runs an end-to-end acceptance suite inside a
// REAL hardened full Runtime Docker container (freshly compiled og-init + runtime-agent +
// runtime/bin/* overlaid on a real full Runtime image containing genuine claude, codex, opencode,
// pi, t3, python3, and git binaries) wired to real PostgreSQL 18, real River, real Docker Node
// Agent, and real mTLS CredentialProxy Model Gateway (/m/anthropic, /m/responses, /m/chat, replay):
//  1. River auto_drive=true + real og-eval-seed (HTTP git clone & commit SHA check) +
//     og-eval-run --driver coding_agent_loop (3-turn edit -> verify_recipe -> L5 ledger -> async scrubbed payloads -> purge).
//  2. Real headless vendor CLI binaries (claude-code, codex, opencode, pi) driven via
//     /opt/opengent/bin/og-eval-run -> /opt/opengent/bin/{claude,codex,opencode,pi} R8 wrappers ->
//     real container loopback proxy -> real mTLS Model Gateway /m/ -> deterministic fake upstream,
//     verifying exit 0, L5 ledger tokens, R8 personal-login blocks, and full container cleanup.
//  3. Real Gate B (og-gate-b-step all 8 PRD §9.4 steps including real replay plugin stream_output
//     and real t3 SIGTERM restart) via POST /runtimes/{id}:verify on the hardened full container.
func TestEvalFullRuntimeRealCLIDriversAndGateBEndToEnd(t *testing.T) {
	ctx := context.Background()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	require.NoError(t, err)
	defer func() { _ = cli.Close() }()

	goarch := goarchOfDocker(t, cli)
	baseFullImage := discoverFullRuntimeImage(t, cli, goarch)
	if baseFullImage == "" {
		t.Skip("no cached full OpenGent Runtime image with real claude/codex/opencode/pi/t3 binaries found; set OPENGENT_FULL_RUNTIME_IMAGE to run")
	}
	t.Logf("using full runtime base image: %s", baseFullImage)

	image := buildFullRuntimeOverlayImage(t, cli, baseFullImage, goarch)
	seedRef, seedSHA := startLocalHTTPGitSeedRepo(t)

	const (
		evalMasterKey  = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		upstreamSecret = "sk-ant-realCliUpstreamSecret987654321"
	)
	upstream, upStats := startMultiProtocolFakeUpstream(t, upstreamSecret)

	enrollListen, enrollPublic := reachableFromContainers(t)
	credListen, credPublic := reachableFromContainers(t)

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = evalMasterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.EnrollListenAddr, cfg.Tunnel.EnrollPublicAddr = enrollListen, enrollPublic
		cfg.Tunnel.CredentialPublicAddr = credPublic
	})
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)

	// Preserve platform settings across test runs.
	origSettings, err := db.Queries().GetPlatformSettings(ctx)
	require.NoError(t, err)
	origMGSettings, err := db.Queries().GetModelGatewaySettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(ctx, `UPDATE platform_settings SET verification = $1, model_gateway_settings = $2 WHERE id = 'default'`, origSettings.Verification, origMGSettings)
	})

	// Real mTLS CredentialProxy + ModelGateway (/m/anthropic, /m/responses, /m/chat, replay + AsyncEvalPayloadQueue).
	gwDiscard := slog.New(slog.DiscardHandler)
	stopCred, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credListen, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: evalMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 4 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour,
		},
	}, db, lp.built.CA, clock.Real{}, gwDiscard)
	require.NoError(t, err)
	t.Cleanup(stopCred)

	// Register and run real Docker Node Agent (hardened ReadOnlyRootfs + CapDrop ALL).
	targetID := c.do(http.MethodPost, "/targets", map[string]any{"name": "full-rt-docker", "type": "docker"}, bearer(w.adminA), hA).str("id")
	regToken := c.do(http.MethodPost, "/targets/"+targetID+"/registration-tokens", nil, bearer(w.adminA), hA).str("token")
	stateDir := t.TempDir()
	_, err = app.RegisterNode(ctx, app.NodeRegistration{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), Token: regToken, StateDir: stateDir,
	}, gwDiscard)
	require.NoError(t, err)

	runCtx, cancelNode := context.WithCancel(ctx)
	nodeDone := make(chan struct{})
	go func() {
		_ = app.RunNode(runCtx, app.NodeOptions{
			StateDir: stateDir, SubnetPool: reachableSubnetPool, Egress: app.EgressOpen,
			Development: true, Scope: testNodeScope(),
		}, gwDiscard)
		close(nodeDone)
	}()
	t.Cleanup(func() { cancelNode(); <-nodeDone })
	eventually(t, "docker node ready", func() bool {
		its, _ := c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.adminA), hA).body["items"].([]any)
		return len(its) == 1 && its[0].(map[string]any)["status"] == "ready"
	})

	var trackedContainers []string
	t.Cleanup(func() {
		for _, cname := range trackedContainers {
			if t.Failed() {
				if out, _ := dockerLogs(cname); len(out) > 0 {
					t.Logf("container %s logs:\n%s", cname, string(out))
				}
			}
			_, _ = cli.ContainerRemove(context.Background(), cname, dockerclient.ContainerRemoveOptions{Force: true})
			for _, vol := range []string{cname + "-home", cname + "-workspace"} {
				_, _ = cli.VolumeRemove(context.Background(), vol, dockerclient.VolumeRemoveOptions{Force: true})
			}
		}
		_, _ = cli.NetworkRemove(context.Background(), "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})

	// Publish full overlay image as default Runtime.
	rtID := useDefaultRuntime(t, c, w.super, image)

	adminID := mustUserID(t, c, w.adminA)
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, aerr := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member",
		})
		return aerr
	}))

	// Enable 3-level Eval body capture (independent of model_gateway_body_capture).
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":          "standard",
		"allow_member_capabilities":  true,
		"model_gateway_body_capture": false,
		"eval_body_capture":          true,
	}, bearer(w.adminA)), http.StatusOK, "")

	// Helper: create native Model Gateway provider + published route group for a given protocol & model slug.
	seedRouteGroup := func(upProv, proto, slug string) string {
		t.Helper()
		pResp := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": "opengent", "name": "fullcli-" + proto + "-" + uniqueSlug("p"),
			"upstream_provider": upProv, "upstream_base_url": "https://upstream.example.com",
		}, bearer(w.adminA), hA)
		expect(t, pResp, http.StatusCreated, "")
		provID := pResp.str("id")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+provID+"/accounts", map[string]any{
			"account_label": "acct", "auth_kind": "api_key", "api_key": "sk-fullcli-" + proto + "-0001",
		}, bearer(w.adminA), hA), http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+provID+"/models", map[string]any{
			"backend_model": "backend-" + slug, "model_slug": slug, "protocols": []string{proto},
		}, bearer(w.adminA), hA), http.StatusCreated, "")
		rgResp := c.do(http.MethodPost, "/model-route-groups", map[string]any{
			"name": "rg-" + proto + "-" + uniqueSlug("r"), "model_slug": slug,
			"members": []any{map[string]any{"provider_id": provID, "backend_model": "backend-" + slug, "protocol": proto}},
		}, bearer(w.adminA), hA)
		expect(t, rgResp, http.StatusCreated, "")
		rgID := rgResp.str("id")
		expect(t, c.do(http.MethodPost, "/model-route-groups/"+rgID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA), http.StatusOK, "")
		execSQL(t, store.Scope{TenantID: w.tenantA},
			`UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`,
			w.tenantA, provID, upstream.URL)
		syncGatewayProviderSecretBindingsForTest(t, w.tenantA, provID)
		return rgID
	}

	rgAnthropic := seedRouteGroup("anthropic", "anthropic", "eval-claude-m")
	rgResponses := seedRouteGroup("openai", "responses", "eval-codex-m")
	rgChat := seedRouteGroup("openai", "chat", "eval-chat-m")

	waitPurged := func(instID string) {
		t.Helper()
		cname := "og-" + instID
		eventually(t, "ephemeral container "+instID+" purged", func() bool {
			var st string
			_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, instID).Scan(&st)
			})
			if st != string(domain.StatePurged) {
				return false
			}
			_, cerr := cli.ContainerInspect(ctx, cname, dockerclient.ContainerInspectOptions{})
			return cerr != nil
		})
	}

	// =========================================================================
	// 1. River auto_drive=true + real og-eval-seed (HTTP git clone + SHA verify)
	//    + real og-eval-run --driver coding_agent_loop (3-turn tool edit)
	// =========================================================================
	loopSuiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id":  w.p1,
		"name":        "full-docker-loop-" + uniqueSlug("s"),
		"seed_kind":   "git_ref",
		"seed_ref":    seedRef,
		"seed_digest": seedSHA,
		"verify_recipe": map[string]any{
			"recipe_id":       "eval-verify-loop",
			"command":         []string{"/bin/sh", "-c", "grep -q FIXED_BY_LOOP_IN_DOCKER /workspace/app.txt"},
			"timeout_seconds": 30,
		},
	}, bearer(w.adminA), hA)
	expect(t, loopSuiteResp, http.StatusCreated, "")
	loopSuiteID := loopSuiteResp.str("id")
	expect(t, c.do(http.MethodPut, "/eval/suites/"+loopSuiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA), http.StatusOK, "")

	loopRunResp := c.do(http.MethodPost, "/eval/suites/"+loopSuiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms":         []any{map[string]any{"arm_key": "loop", "route_group_id": rgChat, "requested_model": "eval-chat-m", "max_concurrency": 1}},
	}, bearer(w.adminA), hA)
	expect(t, loopRunResp, http.StatusCreated, "")
	loopRunID := loopRunResp.str("id")

	loopClaim := c.do(http.MethodPost, "/eval/runs/"+loopRunID+"/trials", map[string]any{
		"arm":             map[string]any{"arm_key": "loop", "route_group_id": rgChat, "requested_model": "eval-chat-m", "max_concurrency": 1},
		"target_id":       targetID,
		"auto_drive":      true,
		"agent_driver":    "coding_agent_loop",
		"max_turns":       5,
		"task_prompt":     "DOCKER_CODING_LOOP_TASK: inspect app.txt and fix BROKEN_SEED_VALUE",
		"auto_complete":   true,
		"timeout_seconds": 120,
	}, bearer(w.adminA), hA)
	expect(t, loopClaim, http.StatusCreated, "")
	loopTrialID := loopClaim.str("id")
	loopInstID := loopClaim.str("instance_id")
	trackedContainers = append(trackedContainers, "og-"+loopInstID)

	var loopFinal response
	eventually(t, "River auto_drive coding_agent_loop in real full Docker container finishes", func() bool {
		loopFinal = c.do(http.MethodGet, "/eval/trials/"+loopTrialID, nil, bearer(w.adminA), hA)
		st := loopFinal.str("status")
		return st == eval.TrialStatusPassed || st == eval.TrialStatusFailed || st == eval.TrialStatusInfraError
	})
	require.Equal(t, eval.TrialStatusPassed, loopFinal.str("status"), "loop trial failed: %v", loopFinal.body)
	require.Equal(t, eval.SeedStatusReady, loopFinal.str("seed_status"))
	require.Equal(t, eval.DriveStateCompleted, loopFinal.str("drive_state"))
	loopLedger := loopFinal.body["ledger_summary"].(map[string]any)
	require.GreaterOrEqual(t, int64(loopLedger["request_count"].(float64)), int64(3))

	// Verify async Eval payload queue persisted & scrubbed upstreamSecret!
	eventually(t, "async eval payloads captured for coding_agent_loop", func() bool {
		pResp := c.do(http.MethodGet, "/eval/trials/"+loopTrialID+"/payloads", nil, bearer(w.adminA), hA)
		return pResp.status == http.StatusOK && len(items(pResp)) >= 1
	})
	loopPayloads := items(c.do(http.MethodGet, "/eval/trials/"+loopTrialID+"/payloads", nil, bearer(w.adminA), hA))
	for _, pl := range loopPayloads {
		respText, _ := pl["response_body"].(string)
		require.NotContains(t, respText, upstreamSecret, "upstream secret must be scrubbed before async persistence")
	}
	waitPurged(loopInstID)

	// =========================================================================
	// 2. ALL 4 REAL VENDOR CLI BINARIES (claude, codex, opencode, pi)
	//    driven via /opt/opengent/bin/og-eval-run -> R8 wrapper -> loopback
	//    proxy -> real mTLS Gateway /m/{anthropic,responses,chat}
	// =========================================================================
	cliSuiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id":  w.p1,
		"name":        "full-docker-real-clis-" + uniqueSlug("s"),
		"seed_kind":   "git_ref",
		"seed_ref":    seedRef,
		"seed_digest": seedSHA,
		"verify_recipe": map[string]any{
			"recipe_id":       "eval-verify-cli-output",
			"command":         []string{"/bin/sh", "-c", "test -f /workspace/.opengent/eval/task-output.json && [ \"$(stat -c %a /workspace/.opengent/eval/task-output.json)\" = '600' ]"},
			"timeout_seconds": 30,
		},
	}, bearer(w.adminA), hA)
	expect(t, cliSuiteResp, http.StatusCreated, "")
	cliSuiteID := cliSuiteResp.str("id")
	expect(t, c.do(http.MethodPut, "/eval/suites/"+cliSuiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA), http.StatusOK, "")

	cliRunResp := c.do(http.MethodPost, "/eval/suites/"+cliSuiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{"arm_key": "claude-code", "route_group_id": rgAnthropic, "requested_model": "eval-claude-m", "max_concurrency": 1},
			map[string]any{"arm_key": "codex", "route_group_id": rgResponses, "requested_model": "eval-codex-m", "max_concurrency": 1},
			map[string]any{"arm_key": "opencode", "route_group_id": rgChat, "requested_model": "eval-chat-m", "max_concurrency": 1},
			map[string]any{"arm_key": "pi", "route_group_id": rgChat, "requested_model": "eval-chat-m", "max_concurrency": 1},
		},
	}, bearer(w.adminA), hA)
	expect(t, cliRunResp, http.StatusCreated, "")
	cliRunID := cliRunResp.str("id")

	type cliCase struct {
		driver       string
		routeGroupID string
		model        string
		checkR8Login bool
	}
	cliCases := []cliCase{
		{driver: "claude-code", routeGroupID: rgAnthropic, model: "eval-claude-m", checkR8Login: true},
		{driver: "codex", routeGroupID: rgResponses, model: "eval-codex-m"},
		{driver: "opencode", routeGroupID: rgChat, model: "eval-chat-m"},
		{driver: "pi", routeGroupID: rgChat, model: "eval-chat-m"},
	}

	for _, tc := range cliCases {
		t.Run("real-cli/"+tc.driver, func(t *testing.T) {
			claim := c.do(http.MethodPost, "/eval/runs/"+cliRunID+"/trials", map[string]any{
				"arm":       map[string]any{"arm_key": tc.driver, "route_group_id": tc.routeGroupID, "requested_model": tc.model, "max_concurrency": 1},
				"target_id": targetID,
			}, bearer(w.adminA), hA)
			expect(t, claim, http.StatusCreated, "")
			tid := claim.str("id")
			instID := claim.str("instance_id")
			cname := "og-" + instID
			trackedContainers = append(trackedContainers, cname)
			lp.waitState(t, instID, "running")

			if tc.checkR8Login {
				// Prove R8 personal subscription login blocks hold inside the real hardened full container!
				for _, r8Cmd := range []string{
					"/opt/opengent/bin/claude login",
					"/opt/opengent/bin/codex login",
					"/opt/opengent/bin/opencode auth login",
					"/opt/opengent/bin/pi login",
				} {
					out := dockerExec(t, "10001", cname, "sh", "-c", r8Cmd+" 2>&1; echo EXIT=$?")
					require.Contains(t, out, "EXIT=1", "R8 wrapper failed to block %q: %s", r8Cmd, out)
					require.Contains(t, out, "personal subscription sign-in is disabled", "missing R8 message for %q: %s", r8Cmd, out)
				}
			}

			drive := c.do(http.MethodPost, "/eval/trials/"+tid+":drive", map[string]any{
				"agent_driver":    tc.driver,
				"max_turns":       2,
				"task_prompt":     "Reply briefly with OK.",
				"auto_complete":   true,
				"timeout_seconds": 90,
			}, bearer(w.adminA), hA)
			expect(t, drive, http.StatusOK, "")
			if drive.str("status") != eval.TrialStatusPassed {
				outJSON := dockerExec(t, "10001", cname, "cat", "/workspace/.opengent/eval/task-output.json")
				t.Fatalf("real CLI %s failed: trial=%v\ntask-output.json=%s", tc.driver, drive.body, outJSON)
			}
			require.Equal(t, eval.SeedStatusReady, drive.str("seed_status"))
			ledger := drive.body["ledger_summary"].(map[string]any)
			require.GreaterOrEqual(t, int64(ledger["request_count"].(float64)), int64(1), "real CLI %s must record >=1 request in L5 /m/ ledger", tc.driver)

			if tc.driver == "claude-code" {
				eventually(t, "async eval payload captured for real claude-code", func() bool {
					pResp := c.do(http.MethodGet, "/eval/trials/"+tid+"/payloads", nil, bearer(w.adminA), hA)
					return pResp.status == http.StatusOK && len(items(pResp)) >= 1
				})
				pls := items(c.do(http.MethodGet, "/eval/trials/"+tid+"/payloads", nil, bearer(w.adminA), hA))
				respText, _ := pls[0]["response_body"].(string)
				require.Contains(t, respText, "CLAUDE_REAL_CLI_OK")
				require.NotContains(t, respText, upstreamSecret, "real claude payload must scrub upstream secret")
			}

			waitPurged(instID)
		})
	}

	upStats.mu.Lock()
	require.GreaterOrEqual(t, upStats.anthropicCalls, 1, "real claude-code must reach /m/anthropic")
	require.GreaterOrEqual(t, upStats.responsesCalls, 1, "real codex must reach /m/responses")
	require.GreaterOrEqual(t, upStats.chatCalls, 5, "real coding_agent_loop + opencode + pi must reach /m/chat")
	upStats.mu.Unlock()

	// =========================================================================
	// 3. REAL GATE B (og-gate-b-step all 8 steps + real replay plugin + real t3
	//    SIGTERM restart + zero body persistence) in the real full Docker container!
	// =========================================================================
	expect(t, c.do(http.MethodPut, "/settings", map[string]any{
		"branding":         map[string]any{},
		"default_locale":   "zh-CN",
		"default_timezone": "Asia/Shanghai",
		"verification": map[string]any{
			"tenant_id":      w.tenantA,
			"project_id":     w.p1,
			"owner_id":       adminID,
			"target_id":      targetID,
			"instance_class": "small-1c2g",
		},
	}, bearer(w.super)), http.StatusOK, "")

	verResp := c.do(http.MethodPost, "/runtimes/"+rtID+":verify", nil, bearer(w.super))
	expect(t, verResp, http.StatusAccepted, "")
	require.NoError(t, lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()))

	var latestVer sqlc.RuntimeVerification
	eventually(t, "real Gate B verification completes in full Docker container", func() bool {
		_ = lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC())
		_ = db.WithTx(ctx, func(q *sqlc.Queries) error {
			var verr error
			latestVer, verr = q.GetLatestRuntimeVerification(ctx, rtID)
			return verr
		})
		if latestVer.InstanceID.Valid {
			trackedContainers = append(trackedContainers, "og-"+latestVer.InstanceID.String)
		}
		return latestVer.Status == "passed" || latestVer.Status == "failed"
	})
	require.Equal(t, "passed", latestVer.Status, "real Gate B verification failed: report=%s error=%s", string(latestVer.Report), latestVer.Error)

	var report struct {
		Coverage struct {
			SelfCheck string `json:"selfcheck"`
			GateB     string `json:"gate_b"`
		} `json:"coverage"`
		GateB *struct {
			RuntimeVariant     string `json:"runtime_variant"`
			ExpectedSteps      int    `json:"expected_steps"`
			ConsumedSteps      int    `json:"consumed_steps"`
			UnmatchedHits      int    `json:"unmatched_hits"`
			FallbackAttempts   int    `json:"fallback_attempts"`
			T3RestartsObserved int    `json:"t3_restarts_observed"`
			RequiredT3Restarts int    `json:"required_t3_restarts"`
			BodyPayloadRows    int64  `json:"body_payload_rows"`
			EvalPayloadRows    int64  `json:"eval_payload_rows"`
		} `json:"gate_b"`
	}
	require.NoError(t, json.Unmarshal(latestVer.Report, &report))
	require.Equal(t, "passed", report.Coverage.SelfCheck)
	require.Equal(t, "passed", report.Coverage.GateB, "expected real Gate B passed inside full hardened Docker container; report=%s", string(latestVer.Report))
	require.NotNil(t, report.GateB)
	require.Equal(t, report.GateB.ExpectedSteps, report.GateB.ConsumedSteps, "Gate B must consume all replay steps")
	require.Equal(t, 0, report.GateB.UnmatchedHits, "Gate B must have ZERO unmatched replay hits")
	require.GreaterOrEqual(t, report.GateB.T3RestartsObserved, report.GateB.RequiredT3Restarts, "Gate B must observe real t3 SIGTERM restart PID change")
	require.Equal(t, int64(0), report.GateB.BodyPayloadRows, "RuntimeVerification Gate B must persist ZERO llm_request_payloads rows")
	require.Equal(t, int64(0), report.GateB.EvalPayloadRows, "RuntimeVerification Gate B must persist ZERO eval_trial_payloads rows")
	require.Equal(t, 0, report.GateB.FallbackAttempts, "RuntimeVerification Gate B must have ZERO fallback attempts")
}
