package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-logr/logr"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// ErrBuildsNotEnabled 表示集群没有为自定义镜像构建准备构建命名空间或其中的权限：模式 A 的 Operator Chart 以默认的
// builds.enabled=false 安装，或模式 B 的 RBAC 清单早于 CI7a。
var ErrBuildsNotEnabled = errors.New("image builds are not enabled on this cluster")

// BuildsEnableHint 说明如何让集群成为构建机（随 ErrBuildsNotEnabled 出现在构建的失败消息中）。
const BuildsEnableHint = "install or upgrade the Operator chart with --set builds.enabled=true (mode B: re-apply the RBAC manifest from Admin Web); see ops-image-build.md"

// BuildCheckInterval 是构建调和不能运行（没有 CRD、构建命名空间或权限）时重新检查的间隔，也是它失败后重试的间隔。
const BuildCheckInterval = 2 * time.Minute

// buildAccess 是 BuildNamespace 中的一项权限。
type buildAccess struct {
	group, resource, subresource, verb string
}

// String 返回构建权限检查中的操作与资源描述。
func (a buildAccess) String() string {
	r := a.resource
	if a.subresource != "" {
		r += "/" + a.subresource
	}
	return a.verb + " " + r
}

// reconcilerBuildAccess 是构建调和器需要的权限：缓存同步需要 ImageBuild 与 Pod 的 list / watch（缺少时 informer 永远不能
// 同步），调和需要创建 Pod 与回写状态。
var reconcilerBuildAccess = []buildAccess{
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "list"},
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "watch"},
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", subresource: "status", verb: "update"},
	{resource: "pods", verb: "list"},
	{resource: "pods", verb: "watch"},
	{resource: "pods", verb: "create"},
}

// tunnelBuildAccess 是隧道组件写入一次构建需要的权限（server-side apply：对象不存在时按 create 鉴权）。
var tunnelBuildAccess = []buildAccess{
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "create"},
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "patch"},
	{resource: "secrets", verb: "create"},
	{resource: "secrets", verb: "patch"},
}

// missingBuildAccess 以 SelfSubjectAccessReview 逐项核对 BuildNamespace 中的权限，返回第一个缺少的权限的描述；全部具备时
// 返回空。Chart 默认安装时构建命名空间与其中的 Role 都不存在，核对结果为拒绝（命名空间不存在时 RoleBinding 也不存在）。
func missingBuildAccess(ctx context.Context, reviews authorizationv1client.SelfSubjectAccessReviewInterface, checks []buildAccess) (string, error) {
	for _, a := range checks {
		review, err := reviews.Create(ctx, &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: BuildNamespace, Group: a.group, Resource: a.resource, Subresource: a.subresource, Verb: a.verb,
			}},
		}, metav1.CreateOptions{})
		if err != nil {
			return "", fmt.Errorf("review %s in %s: %w", a, BuildNamespace, err)
		}
		if !review.Status.Allowed {
			return fmt.Sprintf("no permission to %s in namespace %s", a, BuildNamespace), nil
		}
	}
	return "", nil
}

// BuildsReady 报告构建调和器能否在集群中运行：返回空表示可以，否则是不能运行的原因（没有 ImageBuild CRD，或没有构建
// 命名空间中的权限）。
func BuildsReady(ctx context.Context, cfg *rest.Config) (string, error) {
	installed, err := ImageBuildsInstalled(cfg)
	if err != nil {
		return "", err
	}
	if !installed {
		return ErrNoBuildCRD.Error(), nil
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return "", err
	}
	return missingBuildAccess(ctx, cs.AuthorizationV1().SelfSubjectAccessReviews(), reconcilerBuildAccess)
}

// BuildController 在 manager 中运行构建调和（CI7a；模式 A 的 Operator 与模式 B 的控制面共用）。构建是可选功能，它使用
// 独立的 manager（自己的缓存与控制器，只缓存 BuildNamespace）：
//   - 集群没有 ImageBuild CRD、构建命名空间或其中的权限时只记录原因，每 Interval 重新检查，条件满足后开始调和（之后安装
//     CRD 或执行 RBAC 清单不需要重启）；
//   - 它的缓存不能同步或控制器失败时只停止并重试它自己。
//
// 因此构建的 informer 永远不会让实例调和、隧道组件（WaitForCacheSync）卡住，也不会让 Operator 退出。
type BuildController struct {
	Config *rest.Config
	Scheme *runtime.Scheme
	Logger *slog.Logger
	// Required 为真时（Chart builds.enabled=true）条件不满足记为告警，否则为信息。
	Required bool
	// Interval 是重新检查与失败后重试的间隔，默认 BuildCheckInterval。
	Interval time.Duration
	// CacheSyncTimeout 是构建控制器等待缓存同步的时间，默认使用 controller-runtime 的默认值（2 分钟）。
	CacheSyncTimeout time.Duration
	// Ready 报告构建调和能否运行（返回空表示可以）；为空时用 BuildsReady。测试注入。
	Ready func(ctx context.Context) (string, error)
}

var _ manager.LeaderElectionRunnable = (*BuildController)(nil)

// NeedLeaderElection 让构建只在选主成功的副本上调和（与实例调和相同）。
func (c *BuildController) NeedLeaderElection() bool { return true }

// Start 运行到 ctx 取消；从不返回错误，构建调和的任何失败都不会停止所在的 manager。
func (c *BuildController) Start(ctx context.Context) error {
	interval := c.Interval
	if interval <= 0 {
		interval = BuildCheckInterval
	}
	ready := c.Ready
	if ready == nil {
		ready = func(ctx context.Context) (string, error) { return BuildsReady(ctx, c.Config) }
	}
	level := slog.LevelInfo
	if c.Required {
		level = slog.LevelWarn
	}
	lastReason := ""
	for {
		reason, err := ready(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			c.Logger.WarnContext(ctx, "check whether image builds can be reconciled", "error", err)
		case reason != "":
			if reason != lastReason {
				c.Logger.Log(ctx, level, "image builds are not reconciled on this cluster; checking again periodically",
					"reason", reason, "hint", BuildsEnableHint)
			}
			lastReason = reason
		default:
			lastReason = ""
			c.Logger.InfoContext(ctx, "reconciling image builds", "namespace", BuildNamespace)
			err := c.run(ctx)
			if ctx.Err() != nil {
				return nil
			}
			c.Logger.WarnContext(ctx, "image build reconciler stopped; retrying", "error", err, "retry_in", interval)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// run 以独立的 manager 调和 ImageBuild 直到 ctx 取消或它失败（例如缓存不能同步）。
func (c *BuildController) run(ctx context.Context) error {
	ctrlOpts := ctrlconfig.Controller{SkipNameValidation: ptr(true)}
	if c.CacheSyncTimeout > 0 {
		ctrlOpts.CacheSyncTimeout = c.CacheSyncTimeout
	}
	mgr, err := ctrl.NewManager(c.Config, ctrl.Options{
		Scheme:                 c.Scheme,
		Logger:                 logr.FromSlogHandler(c.Logger.Handler()),
		HealthProbeBindAddress: "0",
		Metrics:                metricsserver.Options{BindAddress: "0"},
		// RBAC 只授予构建命名空间中的 ImageBuild 权限：缓存（ImageBuild 与构建 Pod）只覆盖该命名空间。
		Cache:      cache.Options{DefaultNamespaces: map[string]cache.Config{BuildNamespace: {}}},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		Controller: ctrlOpts,
	})
	if err != nil {
		return fmt.Errorf("create image build manager: %w", err)
	}
	if err := SetupBuildReconciler(mgr); err != nil {
		return err
	}
	return mgr.Start(ctx)
}
