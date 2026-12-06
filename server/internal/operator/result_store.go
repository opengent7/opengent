package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// DefaultResultStoreConfigMap 是 Operator 在自身命名空间中持久化未送达 OperationResult 的 ConfigMap 名称（D-126）。
const DefaultResultStoreConfigMap = "opengent-operator-op-results"

const (
	resultStoreDataKey         = "pending.json"
	maxResultStorePayloadBytes = 512 * 1024
	maxStoredMessageBytes      = 256
)

// ErrResultStoreFenced 表示已有更新的 Operator Leader 递增了 ConfigMap 任期号，旧 Leader 禁止继续覆写（D-126）。
var ErrResultStoreFenced = errors.New("operator result store fenced by newer leader")

// ErrResultStoreQuotaExceeded 表示必须持久化的回执体积超出 ConfigMap 安全预算上限。
var ErrResultStoreQuotaExceeded = errors.New("operator durable result store payload exceeds byte budget")

// StoredOperatorResult 是持久化到 Kubernetes ConfigMap 中的待重放或最近操作回执（不含敏感凭据或正文，D-126）。
type StoredOperatorResult struct {
	OperationID string `json:"operation_id"`
	Ok          bool   `json:"ok"`
	ErrorCode   string `json:"error_code,omitempty"`
	Message     string `json:"message,omitempty"`
	FenceSeq    uint64 `json:"fence_seq,omitempty"`
	Durable     bool   `json:"durable,omitempty"`
}

func (s StoredOperatorResult) toProto() *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{
		OperationId: s.OperationID,
		Ok:          s.Ok,
		ErrorCode:   s.ErrorCode,
		Message:     s.Message,
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func toStoredOperatorResult(res *tunnelv1.OperationResult, fenceSeq uint64, durable bool) StoredOperatorResult {
	return StoredOperatorResult{
		OperationID: res.GetOperationId(),
		Ok:          res.GetOk(),
		ErrorCode:   res.GetErrorCode(),
		Message:     truncateUTF8(res.GetMessage(), maxStoredMessageBytes),
		FenceSeq:    fenceSeq,
		Durable:     durable,
	}
}

// ResultSnapshot 同时包含尚未确认送达的 pending 回执与已送达但需防半开连接丢包的最近 durable 回执（D-126）。
type ResultSnapshot struct {
	Pending map[string]StoredOperatorResult `json:"results,omitempty"`
	Last    map[string]StoredOperatorResult `json:"last_results,omitempty"`
}

// ResultStore 持久化 Operator 的待重放及最近 durable OperationResult（尤其是无 CR 支撑的 ErrNotFound / STALE_STOP），
// 使 Operator Pod 重启或选主切换后仍满足 DurableStopAck=true 承诺（D-126）。
type ResultStore interface {
	Load(ctx context.Context) (ResultSnapshot, error)
	Save(ctx context.Context, snap ResultSnapshot) error
}

type persistedOperatorResults struct {
	Epoch   int64                           `json:"epoch,omitempty"`
	Results map[string]StoredOperatorResult `json:"results,omitempty"`
	Last    map[string]StoredOperatorResult `json:"last_results,omitempty"`
}

func decodePersistedOperatorResults(raw []byte) (persistedOperatorResults, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return persistedOperatorResults{}, nil
	}
	if trimmed[0] != '{' {
		return persistedOperatorResults{}, errors.New("top-level JSON value must be an object")
	}
	var payload persistedOperatorResults
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return persistedOperatorResults{}, err
	}
	return payload, nil
}

func marshalResultSnapshot(epoch int64, snap ResultSnapshot) ([]byte, error) {
	return json.Marshal(persistedOperatorResults{
		Epoch:   epoch,
		Results: snap.Pending,
		Last:    snap.Last,
	})
}

// ConfigMapResultStore 以 Operator 命名空间中的 ConfigMap 作为持久后端，并以单调递增 epoch 围栏防止旧 Leader 覆写新 Leader 数据（D-126）。
type ConfigMapResultStore struct {
	client    client.Client
	reader    client.Reader
	namespace string
	name      string

	mu        sync.Mutex
	leaderCtx context.Context
	epoch     int64
}

// NewConfigMapResultStore 创建基于 ConfigMap 的 Operator 回执持久存储。reader 为空时回退到 c。
func NewConfigMapResultStore(c client.Client, reader client.Reader, namespace, name string) *ConfigMapResultStore {
	if reader == nil {
		reader = c
	}
	if name == "" {
		name = DefaultResultStoreConfigMap
	}
	return &ConfigMapResultStore{client: c, reader: reader, namespace: namespace, name: name}
}

// WithLeaderContext 将持久写绑定到选主生命周期 ctx；一旦失主取消，后续 Save 立即中止不再触碰 apiserver（D-126）。
func (s *ConfigMapResultStore) WithLeaderContext(ctx context.Context) *ConfigMapResultStore {
	s.mu.Lock()
	s.leaderCtx = ctx
	s.mu.Unlock()
	return s
}

func (s *ConfigMapResultStore) currentLeaderContext() context.Context {
	s.mu.Lock()
	lctx := s.leaderCtx
	s.mu.Unlock()
	if lctx == nil {
		return context.Background()
	}
	return lctx
}

// Load 绕过本地缓存直连 apiserver 读取当前快照并原子递增 Leader 任期 epoch（建立旧 Leader 围栏，D-126）。
func (s *ConfigMapResultStore) Load(ctx context.Context) (ResultSnapshot, error) {
	const maxAttempts = 6
	for attempt := 0; attempt < maxAttempts; attempt++ {
		cm := &corev1.ConfigMap{}
		err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, cm)
		if apierrors.IsNotFound(err) {
			initial := persistedOperatorResults{Epoch: 1}
			raw, merr := json.Marshal(initial)
			if merr != nil {
				return ResultSnapshot{}, fmt.Errorf("encode initial operator result configmap: %w", merr)
			}
			created := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s.name,
					Namespace: s.namespace,
					Labels:    map[string]string{k8s.LabelManagedBy: k8s.ManagedBy},
				},
				Data: map[string]string{resultStoreDataKey: string(raw)},
			}
			if cerr := s.client.Create(ctx, created); cerr != nil {
				if apierrors.IsAlreadyExists(cerr) {
					continue
				}
				return ResultSnapshot{}, fmt.Errorf("create operator result configmap %s/%s: %w", s.namespace, s.name, cerr)
			}
			s.mu.Lock()
			s.epoch = 1
			s.mu.Unlock()
			return ResultSnapshot{}, nil
		}
		if err != nil {
			return ResultSnapshot{}, fmt.Errorf("read operator result configmap %s/%s: %w", s.namespace, s.name, err)
		}
		payload, derr := decodePersistedOperatorResults([]byte(cm.Data[resultStoreDataKey]))
		if derr != nil {
			return ResultSnapshot{}, fmt.Errorf("decode operator result configmap %s/%s: %w", s.namespace, s.name, derr)
		}
		newEpoch := payload.Epoch + 1
		if newEpoch <= 0 {
			newEpoch = 1
		}
		payload.Epoch = newEpoch
		raw, merr := json.Marshal(payload)
		if merr != nil {
			return ResultSnapshot{}, fmt.Errorf("encode fenced operator result configmap: %w", merr)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[resultStoreDataKey] = string(raw)
		if uerr := s.client.Update(ctx, cm); uerr != nil {
			if apierrors.IsConflict(uerr) {
				continue
			}
			return ResultSnapshot{}, fmt.Errorf("fence operator result configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
		s.mu.Lock()
		s.epoch = newEpoch
		s.mu.Unlock()
		return ResultSnapshot{Pending: payload.Results, Last: payload.Last}, nil
	}
	return ResultSnapshot{}, fmt.Errorf("fence operator result configmap %s/%s: too many conflicts", s.namespace, s.name)
}

// Save 在校验本 Leader 任期 epoch 未被接管且选主 ctx 未取消后，将受字节预算约束的快照原子写入 ConfigMap（D-126）。
func (s *ConfigMapResultStore) Save(ctx context.Context, snap ResultSnapshot) error {
	lctx := s.currentLeaderContext()
	if err := lctx.Err(); err != nil {
		return fmt.Errorf("operator leader context canceled before saving results: %w", err)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	myEpoch := s.epoch
	s.mu.Unlock()
	if myEpoch <= 0 {
		return errors.New("operator result store used before Load")
	}
	raw, err := marshalResultSnapshot(myEpoch, snap)
	if err != nil {
		return fmt.Errorf("encode operator pending results: %w", err)
	}
	if len(raw) > maxResultStorePayloadBytes {
		return fmt.Errorf("%w: %d bytes > %d", ErrResultStoreQuotaExceeded, len(raw), maxResultStorePayloadBytes)
	}
	saveCtx, cancel := context.WithTimeout(lctx, 5*time.Second)
	defer cancel()
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := saveCtx.Err(); err != nil {
			return err
		}
		cm := &corev1.ConfigMap{}
		err := s.reader.Get(saveCtx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, cm)
		if apierrors.IsNotFound(err) {
			created := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s.name,
					Namespace: s.namespace,
					Labels:    map[string]string{k8s.LabelManagedBy: k8s.ManagedBy},
				},
				Data: map[string]string{resultStoreDataKey: string(raw)},
			}
			if cerr := s.client.Create(saveCtx, created); cerr != nil {
				if apierrors.IsAlreadyExists(cerr) {
					continue
				}
				return fmt.Errorf("create operator result configmap %s/%s: %w", s.namespace, s.name, cerr)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("get operator result configmap %s/%s: %w", s.namespace, s.name, err)
		}
		existing, derr := decodePersistedOperatorResults([]byte(cm.Data[resultStoreDataKey]))
		if derr != nil {
			return fmt.Errorf("decode operator result configmap %s/%s before save: %w", s.namespace, s.name, derr)
		}
		if existing.Epoch != myEpoch {
			return fmt.Errorf("%w: local epoch %d != remote epoch %d", ErrResultStoreFenced, myEpoch, existing.Epoch)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[resultStoreDataKey] = string(raw)
		if uerr := s.client.Update(saveCtx, cm); uerr != nil {
			if apierrors.IsConflict(uerr) {
				continue
			}
			return fmt.Errorf("update operator result configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
		return nil
	}
	return fmt.Errorf("update operator result configmap %s/%s: too many conflicts", s.namespace, s.name)
}
