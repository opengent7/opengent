//go:build integration

package test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

const gateBMatrixMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

type gateBMatrixVariant struct {
	name          string
	imageRef      string
	installedCLIs map[string]string
	cliOrder      []string
	expectedCLIs  []string // sorted expected scenario CLI keys
	expectFull    bool
}

type gateBMatrixHooks struct {
	environment string
	observeNode func(ctx context.Context, instID string) string
	assertPurge func(t *testing.T, ctx context.Context, instID string)
}

func gateBMatrixRunCount(t *testing.T) int {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_RUNS"))
	if raw == "" {
		return 5
	}
	n, err := strconv.Atoi(raw)
	require.NoError(t, err, "invalid OPENGENT_GATE_B_RUNS=%q", raw)
	require.GreaterOrEqual(t, n, 1)
	return n
}

func allocateWildcardTCPPort(t *testing.T) int {
	t.Helper()
	lis, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	port := lis.Addr().(*net.TCPAddr).Port
	require.NoError(t, lis.Close())
	return port
}

func eventuallyFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func loadGateBKubeConfig(t *testing.T) (*rest.Config, string) {
	t.Helper()
	if path := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_KUBECONFIG")); path != "" {
		cfg, err := clientcmd.BuildConfigFromFlags("", path)
		require.NoError(t, err, "load OPENGENT_GATE_B_KUBECONFIG=%s", path)
		return cfg, "kubeconfig:" + filepath.Base(path)
	}
	if ctxName := strings.TrimSpace(os.Getenv("OPENGENT_TEST_KUBECONTEXT")); ctxName != "" {
		cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(),
			&clientcmd.ConfigOverrides{CurrentContext: ctxName},
		).ClientConfig()
		require.NoError(t, err, "load OPENGENT_TEST_KUBECONTEXT=%s", ctxName)
		return cfg, "context:" + ctxName
	}
	return nil, ""
}

// TestRuntimeGateBMatrixKubernetes executes the M2 deterministic Gate B acceptance matrix
// against a real Kubernetes cluster (e.g., 3-node k3s master/work1/work2) across both
// D-143 `full` (5 CLIs) and `base` (0 CLIs -> t3) Runtime variants for N consecutive runs
// (default 5 each = 10 real Kubernetes Pod verification runs).
//
// Safe cluster isolation:
//   - Connects a disposable TunnelOnly=true operator in an isolated namespace `og-gateb-op-*`.
//   - Never touches `opengent-system`, existing `opengent-operator`/`opengent-egress`, or other namespaces.
//   - Uses an additive NetworkPolicy in the ephemeral test project namespace allowing egress ONLY to
//     the test Control Plane Enroll and mTLS CredentialProxy ports (zero public internet/model egress).
//   - Explicitly enables all 3 body-capture switches to prove RuntimeVerification hard-forces 0 body rows.
func TestRuntimeGateBMatrixKubernetes(t *testing.T) {
	restCfg, kubeSource := loadGateBKubeConfig(t)
	fullImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_FULL_IMAGE"))
	baseImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_BASE_IMAGE"))
	advertiseHost := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_ADVERTISE_HOST"))
	if restCfg == nil || fullImage == "" || baseImage == "" || advertiseHost == "" {
		t.Skip("set OPENGENT_GATE_B_KUBECONFIG (or OPENGENT_TEST_KUBECONTEXT), OPENGENT_GATE_B_FULL_IMAGE, OPENGENT_GATE_B_BASE_IMAGE, and OPENGENT_GATE_B_ADVERTISE_HOST to run real K8s Gate B matrix")
	}
	runs := gateBMatrixRunCount(t)

	ctx := context.Background()
	kube := kubernetes.NewForConfigOrDie(restCfg)
	dyn := dynamic.NewForConfigOrDie(restCfg)
	aiGVR := schema.GroupVersionResource{Group: "opengent.io", Version: "v1alpha1", Resource: "agentinstances"}

	// Verify cluster reachability and snapshot existing opengent-system pods to prove zero disruption.
	sysPodsBefore, err := kube.CoreV1().Pods(k8s.SystemNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	beforePodUIDs := make(map[string]string, len(sysPodsBefore.Items))
	for _, p := range sysPodsBefore.Items {
		beforePodUIDs[p.Name] = string(p.UID)
	}
	nodesList, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	nodeNames := make([]string, 0, len(nodesList.Items))
	for _, n := range nodesList.Items {
		nodeNames = append(nodeNames, n.Name)
	}
	slices.Sort(nodeNames)
	t.Logf("connected to real Kubernetes (%s): nodes=%v opengent-system pods=%d runs_per_variant=%d",
		kubeSource, nodeNames, len(beforePodUIDs), runs)

	enrollPort := allocateWildcardTCPPort(t)
	credPort := allocateWildcardTCPPort(t)
	enrollListen := fmt.Sprintf("0.0.0.0:%d", enrollPort)
	enrollPublic := net.JoinHostPort(advertiseHost, strconv.Itoa(enrollPort))
	credListen := fmt.Sprintf("0.0.0.0:%d", credPort)
	credPublic := net.JoinHostPort(advertiseHost, strconv.Itoa(credPort))

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gateBMatrixMasterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.Lifecycle.ReadyTimeout = 3 * time.Minute
		cfg.Lifecycle.EnsureTimeout = 3 * time.Minute
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.EnrollListenAddr, cfg.Tunnel.EnrollPublicAddr = enrollListen, enrollPublic
		cfg.Tunnel.CredentialPublicAddr = credPublic
	})
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)

	origSettings, err := db.Queries().GetPlatformSettings(ctx)
	require.NoError(t, err)
	origMGSettings, err := db.Queries().GetModelGatewaySettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(context.Background(), `UPDATE platform_settings SET verification = $1, model_gateway_settings = $2 WHERE id = 'default'`, origSettings.Verification, origMGSettings)
	})

	gwLogger := slog.New(slog.DiscardHandler)
	stopCred, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credListen, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: gateBMatrixMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 4 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour,
		},
	}, db, lp.built.CA, clock.Real{}, gwLogger)
	require.NoError(t, err)
	t.Cleanup(stopCred)

	// Create isolated operator namespace and test project namespace with strict additive NetworkPolicy.
	targetID := c.do(http.MethodPost, "/targets", map[string]any{"name": "gate-b-k3s-matrix", "type": "kubernetes"}, bearer(w.adminA), hA).str("id")
	regToken := c.do(http.MethodPost, "/targets/"+targetID+"/registration-tokens", nil, bearer(w.adminA), hA).str("token")

	rawSuffix := ids.New(ids.Node)
	opNS := "og-gateb-op-" + strings.ToLower(rawSuffix[len(rawSuffix)-8:])
	_, err = kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: opNS}}, metav1.CreateOptions{})
	require.NoError(t, err)

	instNS, err := k8s.NamespaceName(w.tenantA, w.p1)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, ns := range []string{instNS, opNS} {
			_ = kube.CoreV1().Namespaces().Delete(cleanCtx, ns, metav1.DeleteOptions{})
		}
		for _, ns := range []string{instNS, opNS} {
			deadline := time.Now().Add(90 * time.Second)
			for time.Now().Before(deadline) {
				if _, gerr := kube.CoreV1().Namespaces().Get(cleanCtx, ns, metav1.GetOptions{}); apierrors.IsNotFound(gerr) {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
		}
		// Assert live opengent-system pods were completely untouched.
		sysPodsAfter, lerr := kube.CoreV1().Pods(k8s.SystemNamespace).List(cleanCtx, metav1.ListOptions{})
		if lerr == nil {
			for name, uid := range beforePodUIDs {
				found := false
				for _, p := range sysPodsAfter.Items {
					if p.Name == name && string(p.UID) == uid {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("opengent-system pod %s (uid=%s) was unexpectedly modified or restarted", name, uid)
				}
			}
		}
	})

	allowGateBMatrixNetworkPolicy(t, kube, w.tenantA, w.p1, advertiseHost, enrollPort, credPort)

	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(regToken), 0o600))

	// Run TunnelOnly=true operator in isolated opNS so existing cluster opengent-operator reconciles CRs cleanly.
	opCtx, stopOp := context.WithCancel(ctx)
	opDone := make(chan struct{})
	go func() {
		_ = app.RunOperatorWithConfig(opCtx, rest.CopyConfig(restCfg), config.OperatorEntrypoint{
			Namespace:      opNS,
			IdentitySecret: "identity",
			EnrollAddr:     lp.enrollAddr,
			HubAddr:        lp.hubAddr,
			ServerName:     "localhost",
			CAFingerprint:  tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
			TokenFile:      tokenFile,
			ClusterName:    "gate-b-k3s-matrix",
			HealthAddr:     "0",
			MetricsAddr:    "0",
			TunnelOnly:     true,
			Builds:         config.OperatorBuildsOff,
		}, gwLogger)
		close(opDone)
	}()
	t.Cleanup(func() { stopOp(); <-opDone })

	var nodeID string
	eventuallyFor(t, time.Minute, "k8s tunnel operator connected and ready", func() bool {
		its, _ := c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.adminA), hA).body["items"].([]any)
		if len(its) != 1 {
			return false
		}
		m := its[0].(map[string]any)
		nodeID, _ = m["id"].(string)
		return nodeID != "" && m["status"] == "ready" && lp.hub.Connected(nodeID)
	})
	t.Logf("k8s TunnelOnly operator ready: target=%s node=%s opNS=%s instNS=%s", targetID, nodeID, opNS, instNS)

	hooks := gateBMatrixHooks{
		environment: "kubernetes-k3s",
		observeNode: func(ctx context.Context, instID string) string {
			name, nerr := k8s.InstanceName(instID)
			if nerr != nil {
				return ""
			}
			pod, perr := kube.CoreV1().Pods(instNS).Get(ctx, name+"-0", metav1.GetOptions{})
			if perr != nil {
				return ""
			}
			return pod.Spec.NodeName
		},
		assertPurge: func(t *testing.T, ctx context.Context, instID string) {
			t.Helper()
			name, err := k8s.InstanceName(instID)
			require.NoError(t, err)
			eventuallyFor(t, 2*time.Minute, "k8s ephemeral resources purged for "+instID, func() bool {
				_, aiErr := dyn.Resource(aiGVR).Namespace(instNS).Get(ctx, name, metav1.GetOptions{})
				_, stsErr := kube.AppsV1().StatefulSets(instNS).Get(ctx, name, metav1.GetOptions{})
				_, podErr := kube.CoreV1().Pods(instNS).Get(ctx, name+"-0", metav1.GetOptions{})
				_, pvcErr := kube.CoreV1().PersistentVolumeClaims(instNS).Get(ctx, name+"-home", metav1.GetOptions{})
				return apierrors.IsNotFound(aiErr) && apierrors.IsNotFound(stsErr) &&
					apierrors.IsNotFound(podErr) && apierrors.IsNotFound(pvcErr)
			})
		},
	}

	runGateBMatrixSuite(t, lp, fullImage, baseImage, runs, hooks)
}

// TestRuntimeGateBMatrixDocker executes the identical M2 deterministic Gate B acceptance matrix
// against a real hardened Docker Node Agent across both `full` (5 CLIs) and `base` (0 CLIs -> t3)
// Runtime variants for N consecutive runs (default 5 each = 10 real Docker container runs).
func TestRuntimeGateBMatrixDocker(t *testing.T) {
	fullImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_DOCKER_FULL_IMAGE"))
	if fullImage == "" {
		fullImage = strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_FULL_IMAGE"))
	}
	baseImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_DOCKER_BASE_IMAGE"))
	if baseImage == "" {
		baseImage = strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_BASE_IMAGE"))
	}
	if fullImage == "" || baseImage == "" {
		t.Skip("set OPENGENT_GATE_B_DOCKER_FULL_IMAGE and OPENGENT_GATE_B_DOCKER_BASE_IMAGE (or OPENGENT_GATE_B_FULL_IMAGE / OPENGENT_GATE_B_BASE_IMAGE) to run real Docker Gate B matrix")
	}
	runs := gateBMatrixRunCount(t)

	ctx := context.Background()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	require.NoError(t, err)
	defer func() { _ = cli.Close() }()

	enrollListen, enrollPublic := reachableFromContainers(t)
	credListen, credPublic := reachableFromContainers(t)

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gateBMatrixMasterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.Lifecycle.ReadyTimeout = 3 * time.Minute
		cfg.Lifecycle.EnsureTimeout = 3 * time.Minute
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.EnrollListenAddr, cfg.Tunnel.EnrollPublicAddr = enrollListen, enrollPublic
		cfg.Tunnel.CredentialPublicAddr = credPublic
	})
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)

	origSettings, err := db.Queries().GetPlatformSettings(ctx)
	require.NoError(t, err)
	origMGSettings, err := db.Queries().GetModelGatewaySettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(context.Background(), `UPDATE platform_settings SET verification = $1, model_gateway_settings = $2 WHERE id = 'default'`, origSettings.Verification, origMGSettings)
	})

	gwLogger := slog.New(slog.DiscardHandler)
	stopCred, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credListen, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: gateBMatrixMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 4 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour,
		},
	}, db, lp.built.CA, clock.Real{}, gwLogger)
	require.NoError(t, err)
	t.Cleanup(stopCred)

	targetID := c.do(http.MethodPost, "/targets", map[string]any{"name": "gate-b-docker-matrix", "type": "docker"}, bearer(w.adminA), hA).str("id")
	regToken := c.do(http.MethodPost, "/targets/"+targetID+"/registration-tokens", nil, bearer(w.adminA), hA).str("token")
	stateDir := t.TempDir()
	_, err = app.RegisterNode(ctx, app.NodeRegistration{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), Token: regToken, StateDir: stateDir,
	}, gwLogger)
	require.NoError(t, err)

	runCtx, cancelNode := context.WithCancel(ctx)
	nodeDone := make(chan struct{})
	go func() {
		_ = app.RunNode(runCtx, app.NodeOptions{
			StateDir: stateDir, SubnetPool: reachableSubnetPool, Egress: app.EgressOpen,
			Development: true, Scope: testNodeScope(),
		}, gwLogger)
		close(nodeDone)
	}()
	t.Cleanup(func() {
		cancelNode()
		<-nodeDone
		_, _ = cli.NetworkRemove(context.Background(), "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})

	eventuallyFor(t, time.Minute, "docker node ready", func() bool {
		its, _ := c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.adminA), hA).body["items"].([]any)
		return len(its) == 1 && its[0].(map[string]any)["status"] == "ready"
	})

	hooks := gateBMatrixHooks{
		environment: "docker",
		observeNode: func(context.Context, string) string { return "docker-local" },
		assertPurge: func(t *testing.T, ctx context.Context, instID string) {
			t.Helper()
			cname := "og-" + instID
			eventuallyFor(t, time.Minute, "docker container & volumes purged for "+instID, func() bool {
				_, cErr := cli.ContainerInspect(ctx, cname, dockerclient.ContainerInspectOptions{})
				_, hErr := cli.VolumeInspect(ctx, cname+"-home", dockerclient.VolumeInspectOptions{})
				_, wErr := cli.VolumeInspect(ctx, cname+"-workspace", dockerclient.VolumeInspectOptions{})
				return cErr != nil && hErr != nil && wErr != nil
			})
		},
	}

	runGateBMatrixSuite(t, lp, fullImage, baseImage, runs, hooks)
}

func allowGateBMatrixNetworkPolicy(t *testing.T, kube kubernetes.Interface, tenantID, projectID, advertiseHost string, enrollPort, credPort int) {
	t.Helper()
	ctx := context.Background()
	nsObj, err := k8s.RenderNamespace(tenantID, projectID, k8s.NamespaceQuota{})
	require.NoError(t, err)
	if _, err := kube.CoreV1().Namespaces().Create(ctx, nsObj.Namespace, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		require.NoError(t, err)
	}
	tcp := corev1.ProtocolTCP
	port := func(p int32) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(p)
		return networkingv1.NetworkPolicyPort{Port: &v, Protocol: &tcp}
	}
	np := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "gateb-matrix-test-access", Namespace: nsObj.Namespace.Name},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{k8s.LabelManagedBy: k8s.ManagedBy}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From:  []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0"}}},
				Ports: []networkingv1.NetworkPolicyPort{port(k8s.ForwardPort), port(k8s.ControlPort)},
			}},
			// Strictly allow egress ONLY to the test Control Plane Enroll and mTLS CredentialProxy ports.
			// All external internet / real model provider endpoints remain blocked by default-deny NetworkPolicy.
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: advertiseHost + "/32"}}},
				Ports: []networkingv1.NetworkPolicyPort{
					port(int32(enrollPort)), //nolint:gosec // valid ephemeral TCP port
					port(int32(credPort)),   //nolint:gosec // valid ephemeral TCP port
				},
			}},
		},
	}
	_, err = kube.NetworkingV1().NetworkPolicies(nsObj.Namespace.Name).Create(ctx, np, metav1.CreateOptions{})
	require.NoError(t, err)
}

func runGateBMatrixSuite(t *testing.T, lp *lifecyclePlatform, fullImage, baseImage string, runs int, hooks gateBMatrixHooks) {
	t.Helper()
	ctx := context.Background()
	c, w := lp.c, lp.w

	adminID := mustUserID(t, c, w.adminA)
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, aerr := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member",
		})
		return aerr
	}))

	// Deliberately enable ALL body-capture opt-in switches (platform + tenant MG + tenant Eval)
	// to prove D-144 invariant: RuntimeVerification HARD-FORCES body capture OFF (0 persisted rows).
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":          "standard",
		"allow_member_capabilities":  true,
		"model_gateway_body_capture": true,
		"eval_body_capture_enabled":  true,
	}, bearer(w.adminA)), http.StatusOK, "")

	expect(t, c.do(http.MethodPut, "/settings", map[string]any{
		"branding":         map[string]any{},
		"default_locale":   "zh-CN",
		"default_timezone": "Asia/Shanghai",
		"verification": map[string]any{
			"tenant_id":      w.tenantA,
			"project_id":     w.p1,
			"owner_id":       adminID,
			"instance_class": "small-1c2g",
		},
	}, bearer(w.super)), http.StatusOK, "")

	variants := []gateBMatrixVariant{
		{
			name:     "full",
			imageRef: fullImage,
			installedCLIs: map[string]string{
				"antigravity": "1.5.26",
				"claude-code": "2.1.300",
				"codex":       "0.162.1",
				"opencode":    "2.4.6",
				"pi":          "1.8.0",
			},
			cliOrder:     []string{"claude-code", "codex", "opencode", "pi", "antigravity"},
			expectedCLIs: []string{"antigravity", "claude-code", "codex", "opencode", "pi"},
			expectFull:   true,
		},
		{
			name:          "base",
			imageRef:      baseImage,
			installedCLIs: map[string]string{},
			cliOrder:      []string{},
			expectedCLIs:  []string{"t3"},
			expectFull:    false,
		},
	}

	for _, v := range variants {
		t.Run(hooks.environment+"/"+v.name, func(t *testing.T) {
			rtVersion := fmt.Sprintf("gateb-%s-%s", v.name, ids.New(ids.RuntimeVersion)[4:14])
			createResp := c.do(http.MethodPost, "/runtimes", map[string]any{
				"version":    rtVersion,
				"image":      v.imageRef,
				"t3_version": "0.1.15-og-ea95579761",
			}, bearer(w.super))
			expect(t, createResp, http.StatusCreated, "")
			rtID := createResp.str("id")

			if len(v.installedCLIs) > 0 || len(v.cliOrder) > 0 {
				rawCLIs, merr := json.Marshal(v.installedCLIs)
				require.NoError(t, merr)
				require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
					_, uerr := q.BackfillRuntimeVersionManifestMetadata(ctx, sqlc.BackfillRuntimeVersionManifestMetadataParams{
						ID:            rtID,
						InstalledClis: rawCLIs,
						CliOrder:      v.cliOrder,
					})
					return uerr
				}))
			}

			expectedFixture := replay.DefaultGateBFixtureForCLIs(v.expectedCLIs)
			expectedDigest, derr := expectedFixture.Digest()
			require.NoError(t, derr)

			nodesObserved := map[string]int{}

			for runIdx := 1; runIdx <= runs; runIdx++ {
				started := time.Now()
				verResp := c.do(http.MethodPost, "/runtimes/"+rtID+":verify", nil, bearer(w.super))
				expect(t, verResp, http.StatusAccepted, "")
				verID := verResp.str("id")

				// Kick off pending -> running instance creation.
				require.NoError(t, lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()))

				var (
					latestVer sqlc.RuntimeVerification
					instID    string
					podNode   string
				)
				eventuallyFor(t, 4*time.Minute, fmt.Sprintf("%s %s run %d/%d verification", hooks.environment, v.name, runIdx, runs), func() bool {
					if serr := lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()); serr != nil {
						t.Logf("[%s/%s run %d] sweep warning: %v", hooks.environment, v.name, runIdx, serr)
					}
					_ = db.WithTx(ctx, func(q *sqlc.Queries) error {
						var verr error
						latestVer, verr = q.GetLatestRuntimeVerification(ctx, rtID)
						return verr
					})
					if latestVer.ID != verID {
						return false
					}
					if latestVer.InstanceID.Valid && latestVer.InstanceID.String != "" {
						instID = latestVer.InstanceID.String
						if podNode == "" && hooks.observeNode != nil {
							podNode = hooks.observeNode(ctx, instID)
						}
					}
					return latestVer.Status == "passed" || latestVer.Status == "failed"
				})
				elapsed := time.Since(started)
				if podNode != "" {
					nodesObserved[podNode]++
				}

				require.Equal(t, "passed", latestVer.Status,
					"[%s/%s run %d/%d] verification failed: error=%q report=%s",
					hooks.environment, v.name, runIdx, runs, latestVer.Error, string(latestVer.Report))

				var report service.RuntimeVerificationReport
				require.NoError(t, json.Unmarshal(latestVer.Report, &report))
				require.NotNil(t, report.Coverage)
				require.Equal(t, domain.GateCoveragePassed, report.Coverage.SelfCheck)
				require.Equal(t, domain.GateCoveragePassed, report.Coverage.GateB,
					"[%s/%s run %d/%d] gate_b did not pass: report=%s",
					hooks.environment, v.name, runIdx, runs, string(latestVer.Report))

				// Verify D-143 selfcheck expectations for full vs base.
				checkMap := map[string]string{}
				for _, ch := range report.Checks {
					checkMap[ch.Name] = ch.Status
				}
				require.Equal(t, "pass", checkMap["t3"])
				require.Equal(t, "pass", checkMap["home_writable"])
				require.Equal(t, "pass", checkMap["runtime_running"])
				if v.expectFull {
					require.Equal(t, "pass", checkMap["claude"], "full variant selfcheck must pass claude")
					require.Equal(t, "pass", checkMap["codex"], "full variant selfcheck must pass codex")
				} else {
					require.Equal(t, "skip", checkMap["claude"], "base variant selfcheck must skip claude")
					require.Equal(t, "skip", checkMap["codex"], "base variant selfcheck must skip codex")
				}

				// Verify complete Gate B evidence contract (D-144).
				require.NotNil(t, report.GateB)
				gb := report.GateB
				require.Equal(t, v.imageRef, gb.RuntimeDigest)
				require.Equal(t, v.name, gb.RuntimeVariant)
				require.Equal(t, expectedFixture.FixtureID, gb.FixtureID)
				require.Equal(t, expectedDigest, gb.FixtureDigest)
				require.Equal(t, len(v.expectedCLIs), gb.ExpectedSteps)
				require.Equal(t, len(v.expectedCLIs), gb.ConsumedSteps)
				require.Equal(t, 0, gb.UnmatchedHits)
				require.Equal(t, 0, gb.FallbackAttempts)
				require.Equal(t, len(v.expectedCLIs), gb.RequiredT3Restarts)
				require.GreaterOrEqual(t, gb.T3RestartsObserved, len(v.expectedCLIs))
				require.Equal(t, int64(0), gb.BodyPayloadRows, "llm_request_payloads must stay 0 even with capture switches ON")
				require.Equal(t, int64(0), gb.EvalPayloadRows, "eval_trial_payloads must stay 0 even with capture switches ON")

				require.Len(t, gb.Scenarios, len(v.expectedCLIs))
				gotCLIs := make([]string, 0, len(gb.Scenarios))
				for _, sc := range gb.Scenarios {
					gotCLIs = append(gotCLIs, sc.CLI)
					require.Equal(t, domain.GateCoveragePassed, sc.Status, "scenario %s failed: %s", sc.CLI, sc.Error)
					require.Equal(t, service.MandatoryGateBSteps, sc.Steps, "scenario %s missing PRD §9.4 steps", sc.CLI)
				}
				require.Equal(t, v.expectedCLIs, gotCLIs)

				// Double-check DB payload tables directly via RLS tenant scope for this instance.
				require.NotEmpty(t, instID)
				var directLLM, directEval int64
				require.NoError(t, db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
					var qerr error
					directLLM, qerr = q.CountLLMRequestPayloadsByInstance(ctx, sqlc.CountLLMRequestPayloadsByInstanceParams{
						TenantID: w.tenantA, InstanceID: instID,
					})
					if qerr != nil {
						return qerr
					}
					directEval, qerr = q.CountEvalTrialPayloadsByInstance(ctx, sqlc.CountEvalTrialPayloadsByInstanceParams{
						TenantID: w.tenantA, InstanceID: pgtype.Text{String: instID, Valid: true},
					})
					return qerr
				}))
				require.Equal(t, int64(0), directLLM, "direct DB check: llm_request_payloads must be 0")
				require.Equal(t, int64(0), directEval, "direct DB check: eval_trial_payloads must be 0")

				// Verify ephemeral verification instance cleanly purges in both DB and provider backend.
				eventuallyFor(t, 2*time.Minute, fmt.Sprintf("%s %s run %d instance purged in DB", hooks.environment, v.name, runIdx), func() bool {
					_ = lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC())
					var row sqlc.AgentInstance
					gerr := db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
						var e error
						row, e = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: instID})
						return e
					})
					return gerr == nil && row.State == string(domain.StatePurged)
				})
				if hooks.assertPurge != nil {
					hooks.assertPurge(t, ctx, instID)
				}

				t.Logf("PASS [%s/%s] run=%d/%d ver=%s inst=%s node=%s duration=%s consumed=%d/%d t3_restarts=%d/%d unmatched=%d fallback=%d body_rows=%d/%d fixture=%s digest=%s",
					hooks.environment, v.name, runIdx, runs, verID, instID, podNode, elapsed.Round(time.Millisecond),
					gb.ConsumedSteps, gb.ExpectedSteps, gb.T3RestartsObserved, gb.RequiredT3Restarts,
					gb.UnmatchedHits, gb.FallbackAttempts, gb.BodyPayloadRows, gb.EvalPayloadRows,
					gb.FixtureID, gb.FixtureDigest[:19])
			}
			t.Logf("SUMMARY [%s/%s]: %d/%d consecutive PASS runs (nodes_observed=%v)", hooks.environment, v.name, runs, runs, nodesObserved)
		})
	}
}
