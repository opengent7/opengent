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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

const (
	egressPolicyKey           = "policy.json"
	defaultProxyIPTTL         = 30 * time.Second
	defaultProxyIPNegativeTTL = 5 * time.Second
)

type Egress struct {
	Client    client.Client
	Namespace string
	Logger    *slog.Logger

	mu       sync.Mutex
	policy   *tunnelv1.EgressPolicy
	lastHash string
	trigger  chan event.GenericEvent
	builds   map[string]buildEgress

	proxyMu       sync.RWMutex
	proxyIP       string
	proxyIPSet    bool
	proxyIPAt     time.Time
	proxyIPTTL    time.Duration
	proxyIPNegTTL time.Duration
	now           func() time.Time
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
			builder.WithPredicates(e.podPredicate())).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(one),
			builder.WithPredicates(e.servicePredicate())).
		Complete(reconcile.Func(func(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
			return reconcile.Result{}, e.write(ctx)
		}))
}

func (e *Egress) isProxyService(o client.Object) bool {
	return o != nil && o.GetNamespace() == e.Namespace && o.GetName() == k8s.EgressService
}

func (e *Egress) servicePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(ev event.CreateEvent) bool {
			if e.isProxyService(ev.Object) {
				e.InvalidateProxyIP()
			}
			return false
		},
		UpdateFunc: func(ev event.UpdateEvent) bool {
			if e.isProxyService(ev.ObjectNew) || e.isProxyService(ev.ObjectOld) {
				e.InvalidateProxyIP()
			}
			return false
		},
		DeleteFunc: func(ev event.DeleteEvent) bool {
			if e.isProxyService(ev.Object) {
				e.InvalidateProxyIP()
			}
			return false
		},
		GenericFunc: func(ev event.GenericEvent) bool {
			if e.isProxyService(ev.Object) {
				e.InvalidateProxyIP()
			}
			return false
		},
	}
}

type egressPodState struct {
	managed    bool
	instanceID string
	buildID    string
	podIP      string
	deleting   bool
	terminal   bool
}

func extractEgressPodState(o client.Object) (egressPodState, bool) {
	pod, ok := o.(*corev1.Pod)
	if !ok || pod == nil {
		return egressPodState{}, false
	}
	l := pod.Labels
	return egressPodState{
		managed:    l[k8s.LabelManagedBy] == k8s.ManagedBy,
		instanceID: l[k8s.LabelInstance],
		buildID:    l[k8s.LabelBuild],
		podIP:      pod.Status.PodIP,
		deleting:   !pod.DeletionTimestamp.IsZero(),
		terminal:   pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed,
	}, true
}

func (s egressPodState) isTracked() bool {
	return s.managed && (s.instanceID != "" || s.buildID != "")
}

func (s egressPodState) hasActiveAddr() bool {
	return s.isTracked() && !s.terminal && !s.deleting && s.podIP != ""
}

func isEgressProxyPod(o client.Object, namespace string) bool {
	if o == nil || o.GetNamespace() != namespace {
		return false
	}
	return o.GetLabels()["app.kubernetes.io/name"] == k8s.EgressProxyApp
}

func (e *Egress) podPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(ev event.CreateEvent) bool {
			if isEgressProxyPod(ev.Object, e.Namespace) {
				e.InvalidateProxyIP()
				return false
			}
			s, ok := extractEgressPodState(ev.Object)
			return ok && s.hasActiveAddr()
		},
		UpdateFunc: func(ev event.UpdateEvent) bool {
			if isEgressProxyPod(ev.ObjectNew, e.Namespace) || isEgressProxyPod(ev.ObjectOld, e.Namespace) {
				oldPod, ok1 := ev.ObjectOld.(*corev1.Pod)
				newPod, ok2 := ev.ObjectNew.(*corev1.Pod)
				if !ok1 || !ok2 || oldPod.Status.PodIP != newPod.Status.PodIP ||
					oldPod.DeletionTimestamp.IsZero() != newPod.DeletionTimestamp.IsZero() ||
					oldPod.Status.Phase != newPod.Status.Phase {
					e.InvalidateProxyIP()
				}
				return false
			}
			oldState, ok1 := extractEgressPodState(ev.ObjectOld)
			newState, ok2 := extractEgressPodState(ev.ObjectNew)
			if !ok1 || !ok2 {
				return false
			}
			if !oldState.isTracked() && !newState.isTracked() {
				return false
			}
			return oldState != newState
		},
		DeleteFunc: func(ev event.DeleteEvent) bool {
			if isEgressProxyPod(ev.Object, e.Namespace) {
				e.InvalidateProxyIP()
				return false
			}
			s, ok := extractEgressPodState(ev.Object)
			return ok && s.isTracked() && s.podIP != ""
		},
		GenericFunc: func(ev event.GenericEvent) bool {
			if isEgressProxyPod(ev.Object, e.Namespace) {
				e.InvalidateProxyIP()
				return false
			}
			s, ok := extractEgressPodState(ev.Object)
			return ok && s.isTracked()
		},
	}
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

func (e *Egress) clockNow() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func (e *Egress) proxyTTL(found bool) time.Duration {
	if found {
		if e.proxyIPTTL > 0 {
			return e.proxyIPTTL
		}
		return defaultProxyIPTTL
	}
	if e.proxyIPNegTTL > 0 {
		return e.proxyIPNegTTL
	}
	return defaultProxyIPNegativeTTL
}

func (e *Egress) InvalidateProxyIP() {
	e.proxyMu.Lock()
	e.proxyIP = ""
	e.proxyIPSet = false
	e.proxyIPAt = time.Time{}
	e.proxyMu.Unlock()
}

func (e *Egress) ProxyIP(ctx context.Context, reader client.Reader) string {
	now := e.clockNow()
	e.proxyMu.RLock()
	if e.proxyIPSet && now.Sub(e.proxyIPAt) < e.proxyTTL(e.proxyIP != "") {
		ip := e.proxyIP
		e.proxyMu.RUnlock()
		return ip
	}
	e.proxyMu.RUnlock()

	e.proxyMu.Lock()
	defer e.proxyMu.Unlock()
	now = e.clockNow()
	if e.proxyIPSet && now.Sub(e.proxyIPAt) < e.proxyTTL(e.proxyIP != "") {
		return e.proxyIP
	}
	svc := &corev1.Service{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: k8s.EgressService}, svc); err != nil {
		e.Logger.WarnContext(ctx, "egress proxy service not found; instances will have no egress", "error", err)
		if apierrors.IsNotFound(err) {
			e.proxyIP = ""
			e.proxyIPSet = true
			e.proxyIPAt = now
		}
		return ""
	}
	ip := svc.Spec.ClusterIP
	if ip == "" || ip == corev1.ClusterIPNone {
		ip = ""
	}
	e.proxyIP = ip
	e.proxyIPSet = true
	e.proxyIPAt = now
	return ip
}
