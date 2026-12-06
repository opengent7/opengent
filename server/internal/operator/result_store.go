package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// DefaultResultStoreConfigMap 是 Operator 在自身命名空间中持久化未送达 OperationResult 的 ConfigMap 名称（D-126）。
const DefaultResultStoreConfigMap = "opengent-operator-op-results"

const resultStoreDataKey = "pending.json"

// StoredOperatorResult 是持久化到 Kubernetes ConfigMap 中的待重放操作回执（不含敏感凭据或正文，D-126）。
type StoredOperatorResult struct {
	OperationID string `json:"operation_id"`
	Ok          bool   `json:"ok"`
	ErrorCode   string `json:"error_code,omitempty"`
	Message     string `json:"message,omitempty"`
	FenceSeq    uint64 `json:"fence_seq,omitempty"`
}

func (s StoredOperatorResult) toProto() *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{
		OperationId: s.OperationID,
		Ok:          s.Ok,
		ErrorCode:   s.ErrorCode,
		Message:     s.Message,
	}
}

func toStoredOperatorResult(res *tunnelv1.OperationResult, fenceSeq uint64) StoredOperatorResult {
	return StoredOperatorResult{
		OperationID: res.GetOperationId(),
		Ok:          res.GetOk(),
		ErrorCode:   res.GetErrorCode(),
		Message:     res.GetMessage(),
		FenceSeq:    fenceSeq,
	}
}

// ResultStore 持久化 Operator 尚未确认送达控制面的 OperationResult（尤其是无 CR 支撑的 ErrNotFound / STALE_STOP），
// 使 Operator Pod 重启或选主切换后仍满足 DurableStopAck=true 承诺（D-126）。
type ResultStore interface {
	Load(ctx context.Context) (map[string]StoredOperatorResult, error)
	Save(ctx context.Context, pending map[string]StoredOperatorResult) error
}

type persistedOperatorResults struct {
	Results map[string]StoredOperatorResult `json:"results"`
}

// ConfigMapResultStore 以 Operator 命名空间中的 ConfigMap 作为持久后端。
type ConfigMapResultStore struct {
	client    client.Client
	reader    client.Reader
	namespace string
	name      string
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

// Load 绕过本地缓存直连 apiserver 读取尚未送达的操作回执；ConfigMap 尚不存在时返回空表。
func (s *ConfigMapResultStore) Load(ctx context.Context) (map[string]StoredOperatorResult, error) {
	cm := &corev1.ConfigMap{}
	err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, cm)
	if apierrors.IsNotFound(err) {
		return map[string]StoredOperatorResult{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read operator result configmap %s/%s: %w", s.namespace, s.name, err)
	}
	raw := bytes.TrimSpace([]byte(cm.Data[resultStoreDataKey]))
	if len(raw) == 0 {
		return map[string]StoredOperatorResult{}, nil
	}
	var payload persistedOperatorResults
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode operator result configmap %s/%s: %w", s.namespace, s.name, err)
	}
	if payload.Results == nil {
		return map[string]StoredOperatorResult{}, nil
	}
	return payload.Results, nil
}

// Save 将当前待重放回执集合原子写入 ConfigMap（带乐观锁冲突重试）。
func (s *ConfigMapResultStore) Save(ctx context.Context, pending map[string]StoredOperatorResult) error {
	if pending == nil {
		pending = map[string]StoredOperatorResult{}
	}
	raw, err := json.Marshal(persistedOperatorResults{Results: pending})
	if err != nil {
		return fmt.Errorf("encode operator pending results: %w", err)
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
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
