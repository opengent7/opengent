//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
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

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/app/nodeapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

const gateBMatrixMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

type gateBMatrixVariant struct {
	name         string
	imageRef     string
	manifest     domain.RuntimeManifest
	expectedCLIs []string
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

func TestRuntimeGateBMatrixKubernetes(t *testing.T) {
	restCfg, kubeSource := loadGateBKubeConfig(t)
	fullImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_FULL_IMAGE"))
	baseImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_BASE_IMAGE"))
	advertiseHost := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_ADVERTISE_HOST"))
	if restCfg == nil || fullImage == "" || baseImage == "" || advertiseHost == "" {
		t.Skip("set OPENGENT_GATE_B_KUBECONFIG (or OPENGENT_TEST_KUBECONTEXT), OPENGENT_GATE_B_FULL_IMAGE, OPENGENT_GATE_B_BASE_IMAGE, and OPENGENT_GATE_B_ADVERTISE_HOST to run real K8s Gate B matrix")
	}
	variants, metadataErr := gateBMatrixVariants(fullImage, baseImage, false)
	require.NoError(t, metadataErr)
	runs := gateBMatrixRunCount(t)

	ctx := context.Background()
	kube := kubernetes.NewForConfigOrDie(restCfg)
	dyn := dynamic.NewForConfigOrDie(restCfg)
	aiGVR := schema.GroupVersionResource{Group: "opengent.io", Version: "v1alpha1", Resource: "agentinstances"}

	sysPodsBefore, err := kube.CoreV1().Pods(k8s.SystemNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		after, err := kube.CoreV1().Pods(k8s.SystemNamespace).List(context.Background(), metav1.ListOptions{})
		require.NoError(t, err)
		require.Equal(t, gateBSystemPods(sysPodsBefore), gateBSystemPods(after), "system pod UID or restart count changed")
	})
	mode := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_K8S_MODE"))
	if mode == "" {
		mode = service.AccessModeAgent
	}
	require.Contains(t, []string{service.AccessModeAgent, service.AccessModeAPI}, mode)
	apiMode := mode == service.AccessModeAPI
	operatorImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_OPERATOR_IMAGE"))
	egressImage := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_EGRESS_IMAGE"))
	var hubAddr string
	if apiMode {
		require.NotEmpty(t, operatorImage, "set OPENGENT_GATE_B_OPERATOR_IMAGE to the operator under test")
		require.NotEmpty(t, egressImage, "set OPENGENT_GATE_B_EGRESS_IMAGE to the egress component under test")
		hubAddr = net.JoinHostPort(advertiseHost, strconv.Itoa(allocateWildcardTCPPort(t)))
	}
	installKubernetesManifest(t, restCfg, apiMode)
	nodesList, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	nodeNames := make([]string, 0, len(nodesList.Items))
	for _, n := range nodesList.Items {
		nodeNames = append(nodeNames, n.Name)
	}
	slices.Sort(nodeNames)
	t.Logf("connected to real Kubernetes (%s): nodes=%v opengent-system pods=%d runs_per_variant=%d",
		kubeSource, nodeNames, len(sysPodsBefore.Items), runs)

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
		if apiMode {
			cfg.Tunnel.HubPublicAddr = hubAddr
			cfg.Tunnel.K8sOperatorImage, cfg.Tunnel.K8sEgressImage = operatorImage, egressImage
		}
	})
	if apiMode {
		serveHubOn(t, lp, hubAddr)
	}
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
	stopCred, _, err := gatewayapp.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credListen, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: gateBMatrixMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 4 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour,
		},
	}, db, lp.built.CA, clock.Real{}, gwLogger)
	require.NoError(t, err)
	t.Cleanup(stopCred)

	instNS, err := k8s.NamespaceName(w.tenantA, w.p1)
	require.NoError(t, err)
	allowGateBMatrixNetworkPolicy(t, kube, w.tenantA, w.p1, advertiseHost, enrollPort, credPort)
	var targetID string
	if apiMode {
		targetID, _ = createKubernetesAPITarget(t, lp, kube, restCfg)
		assertTunnelPermissions(t, apiServiceAccount(t, kube, restCfg, k8s.TunnelServiceAccount))
		startKubernetesAPIRunner(t, lp)
		eventuallyFor(t, 2*time.Minute, "restricted tunnel and egress workloads ready", func() bool {
			deployment, err := kube.AppsV1().Deployments(k8s.SystemNamespace).Get(ctx, k8s.TunnelDeployment, metav1.GetOptions{})
			if err != nil || deployment.Status.ReadyReplicas < 1 || deployment.Spec.Template.Spec.ServiceAccountName != k8s.TunnelServiceAccount {
				return false
			}
			egress, err := kube.AppsV1().DaemonSets(k8s.SystemNamespace).Get(ctx, k8s.EgressProxyApp, metav1.GetOptions{})
			return err == nil && egress.Status.NumberReady > 0 && egress.Status.NumberReady == egress.Status.DesiredNumberScheduled
		})
	} else {
		targetID = c.do(http.MethodPost, "/targets", map[string]any{
			"name": "gate-b-k3s-matrix", "type": "kubernetes", "access_mode": mode,
		}, bearer(w.adminA), hA).str("id")
		regToken := c.do(http.MethodPost, "/targets/"+targetID+"/registration-tokens", nil, bearer(w.adminA), hA).str("token")
		startChartOperator(t, lp, kube, restCfg, regToken, "gate-b-k3s-matrix")
	}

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
	t.Logf("k8s operator ready: mode=%s target=%s node=%s instNS=%s", mode, targetID, nodeID, instNS)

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
				_, secretErr := kube.CoreV1().Secrets(instNS).Get(ctx, name+"-bootstrap", metav1.GetOptions{})
				return apierrors.IsNotFound(aiErr) && apierrors.IsNotFound(stsErr) &&
					apierrors.IsNotFound(podErr) && apierrors.IsNotFound(pvcErr) && apierrors.IsNotFound(secretErr)
			})
			assertGateBKubernetesReceipt(ctx, t, w.tenantA, instID, targetID, apiMode)
		},
	}

	runGateBMatrixSuite(t, lp, variants, runs, hooks)
}

func gateBSystemPods(pods *corev1.PodList) map[string]map[string]int32 {
	out := make(map[string]map[string]int32, len(pods.Items))
	for _, pod := range pods.Items {
		restarts := make(map[string]int32)
		for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses, pod.Status.EphemeralContainerStatuses) {
			restarts[status.Name] = status.RestartCount
		}
		out[pod.Name+"/"+string(pod.UID)] = restarts
	}
	return out
}

func assertGateBKubernetesReceipt(ctx context.Context, t *testing.T, tenantID, instanceID, targetID string, apiMode bool) {
	t.Helper()
	var lease sqlc.EphemeralInstanceLease
	var inst sqlc.AgentInstance
	var op sqlc.Operation
	require.NoError(t, db.WithTenant(ctx, tenantID, "", func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		lease, err = q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instanceID})
		if err != nil {
			return err
		}
		opID, _, _ := strings.Cut(lease.CurrentDeleteAttemptID, ".")
		op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tenantID, ID: opID})
		return err
	}))
	require.Equal(t, domain.EphemeralLeasePurged, lease.State)
	require.True(t, lease.PurgeVerifiedAt.Valid)
	require.Equal(t, targetID, lease.TargetID)
	require.Equal(t, inst.DataGeneration, lease.DataGeneration)
	require.Equal(t, instanceID, op.InstanceID)
	require.Equal(t, "ok", op.NodeResult)
	require.Equal(t, fmt.Sprintf("%s.%d", op.ID, op.Attempts), lease.CurrentDeleteAttemptID)
	require.Equal(t, lease.CurrentDeleteAttemptID, lease.VerifiedDeleteAttemptID)
	require.Equal(t, !apiMode, op.NodeStorageAbsentVerified, "storage proof must come from the PVC-capable principal")
}

func gateBDockerImage(variant string) string {
	if ref := strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_DOCKER_" + variant + "_IMAGE")); ref != "" {
		return ref
	}
	return strings.TrimSpace(os.Getenv("OPENGENT_GATE_B_" + variant + "_IMAGE"))
}

func TestRuntimeGateBMatrixDocker(t *testing.T) {
	fullImage, baseImage := gateBDockerImage("FULL"), gateBDockerImage("BASE")
	if fullImage == "" || baseImage == "" {
		t.Skip("set OPENGENT_GATE_B_DOCKER_FULL_IMAGE and OPENGENT_GATE_B_DOCKER_BASE_IMAGE (or OPENGENT_GATE_B_FULL_IMAGE / OPENGENT_GATE_B_BASE_IMAGE) to run real Docker Gate B matrix")
	}
	variants, metadataErr := gateBMatrixVariants(fullImage, baseImage, true)
	require.NoError(t, metadataErr)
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
	stopCred, _, err := gatewayapp.ServeCredentials(&config.Gateway{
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
	_, err = nodeapp.RegisterNode(ctx, nodeapp.NodeRegistration{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), Token: regToken, StateDir: stateDir,
	}, gwLogger)
	require.NoError(t, err)

	runCtx, cancelNode := context.WithCancel(ctx)
	nodeDone := make(chan struct{})
	go func() {
		_ = nodeapp.RunNode(runCtx, nodeapp.NodeOptions{
			StateDir: stateDir, SubnetPool: reachableSubnetPool, Egress: nodeapp.EgressOpen,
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

	runGateBMatrixSuite(t, lp, variants, runs, hooks)
}

func allowGateBMatrixNetworkPolicy(t *testing.T, kube kubernetes.Interface, tenantID, projectID, advertiseHost string, enrollPort, credPort int) {
	t.Helper()
	ctx := context.Background()
	nsObj, err := k8s.RenderNamespace(tenantID, projectID, k8s.NamespaceQuota{})
	require.NoError(t, err)
	createInstanceNamespace(t, kube, nsObj.Namespace)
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

func runGateBMatrixSuite(t *testing.T, lp *lifecyclePlatform, variants []gateBMatrixVariant, runs int, hooks gateBMatrixHooks) {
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

	for _, v := range variants {
		t.Run(hooks.environment+"/"+v.name, func(t *testing.T) {
			registered := registerGateBCandidate(t, c, w.super, v)
			rtID := registered.ID
			expectedFixture := replay.DefaultGateBFixtureForCLIs(v.expectedCLIs)
			expectedDigest, derr := expectedFixture.Digest()
			require.NoError(t, derr)

			nodesObserved := map[string]int{}

			for runIdx := 1; runIdx <= runs; runIdx++ {
				started := time.Now()
				verResp := c.do(http.MethodPost, "/runtimes/"+rtID+":verify", nil, bearer(w.super))
				expect(t, verResp, http.StatusAccepted, "")
				verID := verResp.str("id")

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
					"[%s/%s run %d/%d] verification failed: ver=%s inst=%s elapsed=%s",
					hooks.environment, v.name, runIdx, runs, verID, instID, elapsed.Round(time.Millisecond))

				var report service.RuntimeVerificationReport
				require.NoError(t, json.Unmarshal(latestVer.Report, &report))
				require.NotNil(t, report.Coverage)
				require.Equal(t, domain.GateCoveragePassed, report.Coverage.SelfCheck)
				require.Equal(t, domain.GateCoveragePassed, report.Coverage.GateB,
					"[%s/%s run %d/%d] gate_b did not pass: ver=%s inst=%s elapsed=%s evidence=%+v",
					hooks.environment, v.name, runIdx, runs, verID, instID, elapsed.Round(time.Millisecond), report.GateB)

				require.Equal(t, registered.MetadataRevision, latestVer.MetadataRevision)
				require.Equal(t, rtID, latestVer.RuntimeVersionID)
				require.NoError(t, checkGateBSelfChecks(report, v))

				require.NotNil(t, report.GateB)
				gb := report.GateB
				require.Equal(t, v.imageRef, gb.RuntimeDigest)
				require.Equal(t, v.name, gb.RuntimeVariant)
				require.Equal(t, v.manifest.T3Version, gb.T3Version)
				require.True(t, maps.Equal(v.manifest.CLIs, gb.CLIVersions), "Gate B CLI versions differ from the registered manifest")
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

func gateBMatrixVariants(fullImage, baseImage string, docker bool) ([]gateBMatrixVariant, error) {
	prefix := "OPENGENT_GATE_B_"
	if docker && (os.Getenv(prefix+"DOCKER_FULL_METADATA_FILE") != "" || os.Getenv(prefix+"DOCKER_BASE_METADATA_FILE") != "") {
		prefix += "DOCKER_"
	}
	fullPath, basePath := os.Getenv(prefix+"FULL_METADATA_FILE"), os.Getenv(prefix+"BASE_METADATA_FILE")
	if (fullPath == "") != (basePath == "") {
		return nil, fmt.Errorf("provide %sFULL_METADATA_FILE and %sBASE_METADATA_FILE together", prefix, prefix)
	}
	if len(fullImage) > 512 || len(baseImage) > 512 || domain.ValidateImageRef(fullImage) != nil || domain.ValidateImageRef(baseImage) != nil {
		return nil, domain.ErrInvalidImageRef
	}
	_, fullDigest, _ := strings.Cut(fullImage, "@")
	_, baseDigest, _ := strings.Cut(baseImage, "@")
	if fullDigest == baseDigest {
		return nil, fmt.Errorf("full and base must have distinct image digests")
	}

	variants := []gateBMatrixVariant{
		{name: domain.RuntimeVariantFull, imageRef: fullImage, expectedCLIs: []string{"antigravity", "claude-code", "codex", "opencode", "pi"}},
		{name: domain.RuntimeVariantBase, imageRef: baseImage, expectedCLIs: []string{"t3"}},
	}
	for i, path := range []string{fullPath, basePath} {
		v := &variants[i]
		if path == "" {
			v.manifest = legacyGateBManifest(v.name)
			continue
		}
		manifest, err := readGateBMetadata(path, v.name, v.imageRef)
		if err != nil {
			return nil, fmt.Errorf("%s runtime metadata: %w", v.name, err)
		}
		v.manifest = manifest
	}
	full, base := variants[0].manifest, variants[1].manifest
	if full.Version != base.Version || full.T3Version != base.T3Version || full.RuntimeAgentVersion != base.RuntimeAgentVersion ||
		full.MinClientVersion != base.MinClientVersion || full.SettingsDefaultsDigest != base.SettingsDefaultsDigest ||
		full.ControlledAccessV2 != base.ControlledAccessV2 || !slices.Equal(full.Features, base.Features) ||
		!slices.Equal(full.T3V2Migrations, base.T3V2Migrations) {
		return nil, fmt.Errorf("full and base must share the same runtime build metadata")
	}
	return variants, nil
}

var gateBFullCLIOrder = []string{"claude-code", "codex", "opencode", "pi", "antigravity"}

func legacyGateBManifest(variant string) domain.RuntimeManifest {
	m := domain.RuntimeManifest{
		Schema: domain.RuntimeManifestSchema, Version: "gateb-legacy", T3Version: "0.1.15-og-ea95579761",
		Variant: variant, Features: []string{}, CLIsKnown: true,
	}
	if variant == domain.RuntimeVariantFull {
		m.CLIs = map[string]string{
			"antigravity": "1.5.26", "claude-code": "2.1.300", "codex": "0.162.1", "opencode": "2.4.6", "pi": "1.8.0",
		}
		m.CLIOrder = slices.Clone(gateBFullCLIOrder)
	}
	return m
}

func gateBMetadataObject(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil, fmt.Errorf("invalid or duplicate JSON field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil, fmt.Errorf("incomplete JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON data")
	}
	return fields, nil
}

func readGateBMetadata(path, variant, image string) (domain.RuntimeManifest, error) {
	var empty domain.RuntimeManifest
	file, err := os.Open(path)
	if err != nil {
		return empty, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, domain.MaxRuntimeManifestBytes+1))
	if err != nil {
		return empty, err
	}
	if len(raw) > domain.MaxRuntimeManifestBytes {
		return empty, domain.ErrRuntimeManifestTooLarge
	}
	fields, err := gateBMetadataObject(raw)
	if err != nil {
		return empty, err
	}
	var ref string
	if len(fields) != 2 || json.Unmarshal(fields["image"], &ref) != nil || ref != image {
		return empty, fmt.Errorf("metadata must bind the exact candidate image reference")
	}
	rawLabels, err := gateBMetadataObject(fields["labels"])
	if err != nil {
		return empty, err
	}
	labels := make(map[string]string, len(rawLabels))
	for key, value := range rawLabels {
		var s string
		if value[0] != '"' || json.Unmarshal(value, &s) != nil {
			return empty, fmt.Errorf("expected OCI string label")
		}
		if strings.HasPrefix(key, domain.RuntimeLabelPrefix) {
			labels[key] = s
		}
	}
	m, err := domain.ParseRuntimeManifestLabels(labels)
	if err != nil {
		return empty, err
	}
	if m.Variant != variant || m.RuntimeAgentVersion == "" || !m.MinClientVersionKnown || !m.SettingsDefaultsDigestKnown ||
		!m.ControlledAccessV2Known || len(m.T3V2Migrations) == 0 || len(m.Features) == 0 || !m.CLIsKnown {
		return empty, fmt.Errorf("incorrect variant or incomplete runtime evidence")
	}
	if variant == domain.RuntimeVariantFull {
		if !slices.Equal(m.CLIOrder, gateBFullCLIOrder) || len(m.CLIs) != len(gateBFullCLIOrder) {
			return empty, fmt.Errorf("full must declare the five provider layers in order")
		}
		for _, key := range gateBFullCLIOrder {
			if m.CLIs[key] == "" {
				return empty, fmt.Errorf("missing CLI %s", key)
			}
		}
	} else if len(m.CLIs) != 0 || m.CLIOrderKnown {
		return empty, fmt.Errorf("base cannot declare provider layers")
	}
	canonical, err := m.Labels()
	if err != nil {
		return empty, err
	}
	features := strings.Split(labels[domain.RuntimeLabelFeatures], ",")
	slices.Sort(features)
	labels[domain.RuntimeLabelFeatures] = strings.Join(features, ",")
	if !maps.Equal(labels, canonical) {
		for key, value := range canonical {
			if got, ok := labels[key]; !ok || got != value {
				return empty, fmt.Errorf("missing or noncanonical %s", key)
			}
		}
		return empty, fmt.Errorf("unexpected runtime labels")
	}
	return m, nil
}

func registerGateBCandidate(t *testing.T, c *client, super string, v gateBMatrixVariant) sqlc.RuntimeVersion {
	t.Helper()
	alias := fmt.Sprintf("gateb-%s-%.16x", v.name, sha256.Sum256([]byte(v.imageRef)))
	resp := c.do(http.MethodPost, "/runtimes:register-from-image", map[string]any{
		"image": v.imageRef, "version": alias, "manifest": v.manifest, "auto_verify": false,
	}, bearer(super))
	expect(t, resp, http.StatusOK, "")
	require.Empty(t, resp.str("verification_id"))
	runtime, ok := resp.body["runtime"].(map[string]any)
	require.True(t, ok)
	require.NotEmpty(t, runtime["id"])
	var row sqlc.RuntimeVersion
	require.NoError(t, db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetRuntimeVersionByImageRef(t.Context(), v.imageRef)
		return err
	}))
	require.Equal(t, runtime["id"], row.ID)
	require.Equal(t, alias, row.Version)
	require.Equal(t, v.imageRef, row.ImageRef)
	require.Positive(t, row.MetadataRevision)
	require.Equal(t, domain.RuntimeManifestSourceManifest, row.ManifestSource)
	require.Equal(t, v.manifest.Version, row.ManifestVersion)
	require.Equal(t, v.manifest.T3Version, row.T3Version)
	require.Equal(t, v.manifest.RuntimeAgentVersion, row.RuntimeAgentVersion)
	require.Equal(t, v.manifest.MinClientVersion, row.MinClientVersion)
	require.Equal(t, v.manifest.SettingsDefaultsDigest, row.SettingsDefaultsDigest)
	require.Equal(t, v.manifest.ControlledAccessV2Known, row.ControlledAccessV2Known)
	require.Equal(t, v.manifest.ControlledAccessV2, row.ControlledAccessV2)
	require.True(t, row.InstalledClisKnown)
	var installed map[string]string
	require.NoError(t, json.Unmarshal(row.InstalledClis, &installed))
	require.True(t, maps.Equal(v.manifest.CLIs, installed))
	require.True(t, slices.Equal(v.manifest.CLIOrder, row.CliOrder))
	require.ElementsMatch(t, v.manifest.Features, row.Features)
	if v.manifest.T3V2MigrationsKnown {
		var migrations []int
		require.NoError(t, json.Unmarshal(row.T3V2Migrations, &migrations))
		require.Equal(t, v.manifest.T3V2Migrations, migrations)
	} else {
		require.Empty(t, row.T3V2Migrations)
	}
	return row
}

func checkGateBSelfChecks(report service.RuntimeVerificationReport, v gateBMatrixVariant) error {
	order := []string{"t3", "codex", "claude", "home_writable"}
	if v.manifest.T3V2MigrationsKnown {
		order = append(order, "opencode", "pi", "antigravity", "capability_adapters")
	}
	order = append(order, "runtime_running")
	var got []string
	for _, check := range report.Checks {
		if !slices.Contains(order, check.Name) {
			continue
		}
		got = append(got, check.Name)
		want := "pass"
		if v.name == domain.RuntimeVariantBase && slices.Contains([]string{"codex", "claude", "opencode", "pi", "antigravity"}, check.Name) {
			want = "skip"
		}
		if check.Status != want {
			return fmt.Errorf("expected %s selfcheck %s, got %s", check.Name, want, check.Status)
		}
	}
	if !slices.Equal(got, order) {
		return fmt.Errorf("expected selfchecks %v in order, got %v", order, got)
	}
	return nil
}
