package operator

import (
	"bufio"
	"context"
	"log/slog"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// EgressBlocks 从各出站代理 Pod 的日志中收集拦截记录，经隧道上报（需求文档 §8.6.7"可观测"；M2 N1）。代理 DaemonSet 每个
// 节点一个 Pod，按标签定期刷新要跟随的 Pod。合并与分批上报与 Docker 节点共用 egress.BlockBatcher。
type EgressBlocks struct {
	Client    kubernetes.Interface
	Namespace string
	Send      func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Logger    *slog.Logger
	// Refresh 是刷新代理 Pod 列表的间隔，Flush 是上报间隔。
	Refresh, Flush time.Duration
}

// egressSelector 选择出站代理的 Pod（与实例 NetworkPolicy 放行的标签一致）。
const egressSelector = "app.kubernetes.io/name=" + k8s.EgressProxyApp

// Run 跟随代理日志直到 ctx 结束。
func (e *EgressBlocks) Run(ctx context.Context) {
	if e.Refresh <= 0 {
		e.Refresh = 30 * time.Second
	}
	if e.Flush <= 0 {
		e.Flush = 10 * time.Second
	}
	batch := &egress.BlockBatcher{Send: e.Send, Logger: e.Logger}
	var (
		mu        sync.Mutex
		following = map[string]context.CancelFunc{} // Pod UID → 停止跟随
		wg        sync.WaitGroup
	)
	defer func() {
		mu.Lock()
		for _, stop := range following {
			stop()
		}
		mu.Unlock()
		wg.Wait()
	}()
	refresh := func() {
		lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		pods, err := e.Client.CoreV1().Pods(e.Namespace).List(lctx, metav1.ListOptions{LabelSelector: egressSelector})
		cancel()
		if err != nil {
			e.Logger.WarnContext(ctx, "list egress proxy pods", "error", err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		alive := map[string]bool{}
		for _, pod := range pods.Items {
			uid := string(pod.UID)
			alive[uid] = true
			if _, ok := following[uid]; ok || pod.Status.Phase != corev1.PodRunning {
				continue
			}
			pctx, stop := context.WithCancel(ctx)
			following[uid] = stop
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				e.follow(pctx, name, batch)
			}(pod.Name)
		}
		for uid, stop := range following {
			if !alive[uid] {
				stop()
				delete(following, uid)
			}
		}
	}
	refresh()
	tr, tf := time.NewTicker(e.Refresh), time.NewTicker(e.Flush)
	defer tr.Stop()
	defer tf.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tr.C:
			refresh()
		case <-tf.C:
			batch.Flush(ctx)
		}
	}
}

// follow 跟随一个代理 Pod 的日志；连接中断后从最后一条记录的时间继续（跳过已处理的行）。
func (e *EgressBlocks) follow(ctx context.Context, pod string, batch *egress.BlockBatcher) {
	since := time.Now()
	for ctx.Err() == nil {
		st := metav1.NewTime(since)
		rc, err := e.Client.CoreV1().Pods(e.Namespace).GetLogs(pod, &corev1.PodLogOptions{Follow: true, SinceTime: &st}).Stream(ctx)
		if err == nil {
			sc := bufio.NewScanner(rc)
			sc.Buffer(make([]byte, 64<<10), 1<<20)
			for sc.Scan() {
				l, ok := egress.ParseBlockLine(sc.Bytes())
				if !ok || !l.Time.After(since) {
					continue
				}
				since = l.Time
				batch.Add(l)
			}
			_ = rc.Close()
		} else {
			e.Logger.DebugContext(ctx, "follow egress proxy logs", "pod", pod, "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
