package operator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const egressPolicyKey = "policy.json"

type Egress struct {
	Client    client.Client
	Namespace string
	Logger    *slog.Logger

	mu       sync.Mutex
	policy   *tunnelv1.EgressPolicy
	lastHash string
	trigger  chan event.GenericEvent
	builds   map[string]buildEgress
}

type buildEgress struct {
	tenantID string
	rules    *tunnelv1.EgressRules
}

func (e *Egress) SetBuild(buildID, tenantID string, rules *tunnelv1.EgressRules) {
	e.mu.Lock()
	if e.builds == nil {
		e.builds = map[string]buildEgress{}
	}
	e.builds[buildID] = buildEgress{tenantID: tenantID, rules: rules}
	e.mu.Unlock()
	e.kick()
}

func (e *Egress) ClearBuild(buildID string) {
	e.mu.Lock()
	_, ok := e.builds[buildID]
	delete(e.builds, buildID)
	e.mu.Unlock()
	if ok {
		e.kick()
	}
}

func (e *Egress) kick() {
	select {
	case e.trigger <- event.GenericEvent{Object: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: k8s.EgressPolicyConfigMap, Namespace: e.Namespace}}}:
	default:
	}
}

func buildPolicyKey(buildID string) string { return "build:" + buildID }

func withBuilds(p *tunnelv1.EgressPolicy, builds map[string]buildEgress) *tunnelv1.EgressPolicy {
	if len(builds) == 0 {
		return p
	}
	out := &tunnelv1.EgressPolicy{Version: p.GetVersion(), Policies: map[string]*tunnelv1.EgressRules{}}
	out.Instances = append(out.Instances, p.GetInstances()...)
	for k, v := range p.GetPolicies() {
		out.Policies[k] = v
	}
	ids := make([]string, 0, len(builds))
	for id := range builds {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		b := builds[id]
		out.Instances = append(out.Instances, &tunnelv1.EgressInstance{InstanceId: id, TenantId: b.tenantID, Policy: buildPolicyKey(id)})
		out.Policies[buildPolicyKey(id)] = b.rules
	}
	out.Version += "+builds:" + strings.Join(ids, ",")
	return out
}

func NewEgress(c client.Client, namespace string, logger *slog.Logger) *Egress {
	return &Egress{Client: c, Namespace: namespace, Logger: logger, trigger: make(chan event.GenericEvent, 1)}
}

func (e *Egress) SetPolicy(p *tunnelv1.EgressPolicy) {
	e.mu.Lock()
	e.policy = p
	e.mu.Unlock()
	e.kick()
}

func (e *Egress) SetupWithManager(mgr ctrl.Manager) error {
	one := func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: e.Namespace, Name: k8s.EgressPolicyConfigMap}}}
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("egress-policy").
		WatchesRawSource(source.Channel(e.trigger, handler.EnqueueRequestsFromMapFunc(one))).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(one),
			builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
				l := o.GetLabels()
				return l[k8s.LabelManagedBy] == k8s.ManagedBy && (l[k8s.LabelInstance] != "" || l[k8s.LabelBuild] != "")
			}))).
		Complete(reconcile.Func(func(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
			return reconcile.Result{}, e.write(ctx)
		}))
}

func (e *Egress) write(ctx context.Context) error {
	e.mu.Lock()
	p := e.policy
	if p != nil {
		p = withBuilds(p, e.builds)
	}
	e.mu.Unlock()
	if p == nil {
		return nil
	}
	addrs, err := e.instanceAddrs(ctx)
	if err != nil {
		return err
	}
	file, err := egress.BuildPolicyFile(p, func(in *tunnelv1.EgressInstance) (netip.Addr, bool, error) {
		a, ok := addrs[in.GetInstanceId()]
		return a, ok, nil
	})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	e.mu.Lock()
	unchanged := hash == e.lastHash
	e.mu.Unlock()
	if unchanged {
		return nil
	}
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name: k8s.EgressPolicyConfigMap, Namespace: e.Namespace,
			Labels: map[string]string{k8s.LabelManagedBy: k8s.ManagedBy, k8s.LabelComponent: "egress-policy"},
		},
		Data: map[string]string{egressPolicyKey: string(raw)},
	}
	if err := k8s.Apply(ctx, e.Client, cm); err != nil {
		return fmt.Errorf("apply egress policy: %w", err)
	}
	e.mu.Lock()
	e.lastHash = hash
	e.mu.Unlock()
	e.Logger.InfoContext(ctx, "egress policy written", "version", p.GetVersion(), "instances", len(file.Instances))
	return nil
}

func (e *Egress) instanceAddrs(ctx context.Context) (map[string]netip.Addr, error) {
	pods := &corev1.PodList{}
	if err := e.Client.List(ctx, pods, client.MatchingLabels{k8s.LabelManagedBy: k8s.ManagedBy}); err != nil {
		return nil, fmt.Errorf("list instance pods: %w", err)
	}
	out := map[string]netip.Addr{}
	owners := map[netip.Addr][]string{}
	for _, pod := range pods.Items {
		id := pod.Labels[k8s.LabelInstance]
		if id == "" {
			id = pod.Labels[k8s.LabelBuild]
		}
		terminal := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
		if id == "" || terminal || !pod.DeletionTimestamp.IsZero() || pod.Status.PodIP == "" {
			continue
		}
		if a, err := netip.ParseAddr(pod.Status.PodIP); err == nil {
			out[id] = a
			owners[a] = append(owners[a], id)
		}
	}
	for a, ids := range owners {
		if len(ids) > 1 {
			e.Logger.WarnContext(ctx, "egress: pod IP claimed by multiple identities; dropping", "ip", a.String(), "ids", ids)
			for _, id := range ids {
				delete(out, id)
			}
		}
	}
	return out, nil
}

func (e *Egress) ProxyIP(ctx context.Context, reader client.Reader) string {
	svc := &corev1.Service{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: k8s.EgressService}, svc); err != nil {
		e.Logger.WarnContext(ctx, "egress proxy service not found; instances will have no egress", "error", err)
		return ""
	}
	if svc.Spec.ClusterIP == "" || svc.Spec.ClusterIP == corev1.ClusterIPNone {
		return ""
	}
	return svc.Spec.ClusterIP
}
