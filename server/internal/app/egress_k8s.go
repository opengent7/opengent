package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/opengent7/opengent/server/internal/egress"
)

// EgressPolicyKey 是策略 ConfigMap 中保存策略文件的键（与 Operator 一致）。
const EgressPolicyKey = "policy.json"

// egressKubernetes 是出站代理在 K8s 中运行时（Operator Chart 的 DaemonSet，M2 N1）访问 API Server 的部分：读取自身 Service
// 的 ClusterIP 作为 DNS 应答地址，watch 策略 ConfigMap。
type egressKubernetes struct {
	client kubernetes.Interface
}

func newEgressKubernetes() (*egressKubernetes, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster kubernetes config: %w", err)
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &egressKubernetes{client: client}, nil
}

func splitRef(ref string) (namespace, name string, err error) {
	namespace, name, ok := strings.Cut(ref, "/")
	if !ok || namespace == "" || name == "" {
		return "", "", fmt.Errorf("want namespace/name, got %q", ref)
	}
	return namespace, name, nil
}

// serviceIP 读取 Service 的 ClusterIP（Service 与 DaemonSet 同一个 Helm 版本创建，启动时可能尚未分配，重试）。
func (k *egressKubernetes) serviceIP(ctx context.Context, ref string, logger *slog.Logger) (netip.Addr, error) {
	ns, name, err := splitRef(ref)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("proxy service: %w", err)
	}
	for {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		svc, err := k.client.CoreV1().Services(ns).Get(rctx, name, metav1.GetOptions{})
		cancel()
		if err == nil {
			if ip, perr := netip.ParseAddr(svc.Spec.ClusterIP); perr == nil && ip.Is4() {
				return ip, nil
			}
			err = fmt.Errorf("service %s has no IPv4 cluster IP (%q)", ref, svc.Spec.ClusterIP)
		}
		logger.WarnContext(ctx, "waiting for the egress service", "service", ref, "error", err)
		select {
		case <-ctx.Done():
			return netip.Addr{}, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// watchPolicy 跟随策略 ConfigMap：每次变化都重新建表；内容无效时保留原有规则并记录（与策略文件的热加载一致）。
func (k *egressKubernetes) watchPolicy(ctx context.Context, ref string, tables *egress.Tables, logger *slog.Logger) error {
	ns, name, err := splitRef(ref)
	if err != nil {
		return fmt.Errorf("policy configmap: %w", err)
	}
	factory := informers.NewSharedInformerFactoryWithOptions(k.client, 10*time.Minute, informers.WithNamespace(ns),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.FieldSelector = fields.OneTermEqualSelector("metadata.name", name).String()
		}))
	load := func(obj any) {
		cm, ok := obj.(*corev1.ConfigMap)
		if !ok {
			return
		}
		var f egress.PolicyFile
		if err := json.Unmarshal([]byte(cm.Data[EgressPolicyKey]), &f); err != nil {
			logger.ErrorContext(ctx, "parse egress policy configmap; keeping the previous rules", "error", err)
			return
		}
		t, err := egress.NewTable(f)
		if err != nil {
			logger.ErrorContext(ctx, "load egress policy configmap; keeping the previous rules", "error", err)
			return
		}
		tables.Set(t)
		logger.InfoContext(ctx, "egress policy loaded", "instances", len(f.Instances), "policies", len(f.Policies), "resource_version", cm.ResourceVersion)
	}
	inf := factory.Core().V1().ConfigMaps().Informer()
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    load,
		UpdateFunc: func(_, obj any) { load(obj) },
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	<-ctx.Done()
	factory.Shutdown()
	return nil
}
