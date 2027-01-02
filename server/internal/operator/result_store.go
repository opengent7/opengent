package operator

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const DefaultResultStoreConfigMap = k8s.OperatorResults

const (
	resultStoreDataKey         = "pending.json"
	maxResultStorePayloadBytes = 512 * 1024
	maxStoredMessageBytes      = 256
)

var ErrResultStoreFenced = errors.New("operator result store fenced by newer leader")

var ErrResultStoreQuotaExceeded = errors.New("operator durable result store payload exceeds byte budget")

type StoredOperatorResult struct {
	OperationID           string `json:"operation_id"`
	Ok                    bool   `json:"ok"`
	ErrorCode             string `json:"error_code,omitempty"`
	Message               string `json:"message,omitempty"`
	StorageAbsentVerified bool   `json:"storage_absent_verified,omitempty"`
	DataGeneration        int32  `json:"data_generation,omitempty"`
	DataOwnerOpID         string `json:"data_owner_op_id,omitempty"`
	DataVerified          bool   `json:"data_verified,omitempty"`
	MigrationID           string `json:"migration_id,omitempty"`
	MigrationLeaseRole    int32  `json:"migration_lease_role,omitempty"`
	MigrationFenceSeq     uint64 `json:"migration_fence_seq,omitempty"`
	FenceSeq              uint64 `json:"fence_seq,omitempty"`
	Durable               bool   `json:"durable,omitempty"`
}

func (s StoredOperatorResult) toProto() *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{
		OperationId:           s.OperationID,
		Ok:                    s.Ok,
		ErrorCode:             s.ErrorCode,
		Message:               s.Message,
		StorageAbsentVerified: s.StorageAbsentVerified,
		DataGeneration:        s.DataGeneration, DataOwnerOpId: s.DataOwnerOpID, DataVerified: s.DataVerified,
		MigrationId:        s.MigrationID,
		MigrationLeaseRole: tunnelv1.MigrationLeaseRole(s.MigrationLeaseRole),
		MigrationFenceSeq:  s.MigrationFenceSeq,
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
		OperationID:           res.GetOperationId(),
		Ok:                    res.GetOk(),
		ErrorCode:             res.GetErrorCode(),
		Message:               truncateUTF8(res.GetMessage(), maxStoredMessageBytes),
		StorageAbsentVerified: res.GetStorageAbsentVerified(),
		DataGeneration:        res.GetDataGeneration(), DataOwnerOpID: res.GetDataOwnerOpId(), DataVerified: res.GetDataVerified(),
		MigrationID:        res.GetMigrationId(),
		MigrationLeaseRole: int32(res.GetMigrationLeaseRole()),
		MigrationFenceSeq:  res.GetMigrationFenceSeq(),
		FenceSeq:           fenceSeq,
		Durable:            durable,
	}
}

type ResultSnapshot struct {
	Pending map[string]StoredOperatorResult `json:"results,omitempty"`
	Last    map[string]StoredOperatorResult `json:"last_results,omitempty"`
}

type ResultStore interface {
	Load(ctx context.Context) (ResultSnapshot, error)
	Save(ctx context.Context, snap ResultSnapshot) error
}

type persistedOperatorResults struct {
	Epoch   int64                           `json:"epoch,omitempty"`
	FenceID string                          `json:"fence_id,omitempty"`
	Results map[string]StoredOperatorResult `json:"results,omitempty"`
	Last    map[string]StoredOperatorResult `json:"last_results,omitempty"`
}

func newResultStoreFenceID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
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

func marshalResultSnapshot(epoch int64, fenceID string, snap ResultSnapshot) ([]byte, error) {
	return json.Marshal(persistedOperatorResults{
		Epoch:   epoch,
		FenceID: fenceID,
		Results: snap.Pending,
		Last:    snap.Last,
	})
}

func assemblePersistedPayload(epoch int64, fenceID string, bodyJSON []byte) ([]byte, error) {
	if len(bodyJSON) < 2 || bodyJSON[0] != '{' || bodyJSON[len(bodyJSON)-1] != '}' {
		return nil, errors.New("pre-encoded result snapshot body must be a JSON object")
	}
	header, err := json.Marshal(persistedOperatorResults{
		Epoch:   epoch,
		FenceID: fenceID,
	})
	if err != nil {
		return nil, err
	}
	if len(bodyJSON) == 2 {
		return header, nil
	}
	if len(header) == 2 {
		out := make([]byte, len(bodyJSON))
		copy(out, bodyJSON)
		return out, nil
	}
	if len(bodyJSON) > maxResultStorePayloadBytes || len(header) > maxResultStorePayloadBytes || len(bodyJSON)-1 > maxResultStorePayloadBytes-len(header) {
		return nil, fmt.Errorf("%w: result payload exceeds %d bytes", ErrResultStoreQuotaExceeded, maxResultStorePayloadBytes)
	}
	totalLen := len(header) + len(bodyJSON) - 1
	out := make([]byte, 0, totalLen)
	out = append(out, header[:len(header)-1]...)
	out = append(out, ',')
	out = append(out, bodyJSON[1:]...)
	return out, nil
}

type preEncodedResultStore interface {
	savePreEncoded(ctx context.Context, snap ResultSnapshot, bodyJSON []byte) error
}

type ConfigMapResultStore struct {
	client    client.Client
	reader    client.Reader
	namespace string
	name      string

	mu           sync.Mutex
	leaderCtx    context.Context //nolint:containedctx // leader-lease lifecycle context bound to active leadership term
	epoch        int64
	fenceID      string
	cmUID        types.UID
	lastSavedRaw string
	cachedCM     *corev1.ConfigMap
}

func NewConfigMapResultStore(c client.Client, reader client.Reader, namespace, name string) *ConfigMapResultStore {
	if reader == nil {
		reader = c
	}
	if name == "" {
		name = DefaultResultStoreConfigMap
	}
	return &ConfigMapResultStore{client: c, reader: reader, namespace: namespace, name: name}
}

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

func (s *ConfigMapResultStore) Load(ctx context.Context) (ResultSnapshot, error) {
	fenceID, err := newResultStoreFenceID()
	if err != nil {
		return ResultSnapshot{}, fmt.Errorf("generate operator result store fence id: %w", err)
	}
	const maxAttempts = 6
	for attempt := 0; attempt < maxAttempts; attempt++ {
		cm := &corev1.ConfigMap{}
		err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, cm)
		if apierrors.IsNotFound(err) {
			initial := persistedOperatorResults{Epoch: 1, FenceID: fenceID}
			raw, merr := json.Marshal(initial)
			if merr != nil {
				return ResultSnapshot{}, fmt.Errorf("encode initial operator result configmap: %w", merr)
			}
			rawStr := string(raw)
			created := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s.name,
					Namespace: s.namespace,
					Labels:    map[string]string{k8s.LabelManagedBy: k8s.ManagedBy},
				},
				Data: map[string]string{resultStoreDataKey: rawStr},
			}
			if cerr := s.client.Create(ctx, created); cerr != nil {
				if apierrors.IsAlreadyExists(cerr) {
					continue
				}
				return ResultSnapshot{}, fmt.Errorf("create operator result configmap %s/%s: %w", s.namespace, s.name, cerr)
			}
			s.mu.Lock()
			s.epoch = 1
			s.fenceID = fenceID
			s.cmUID = created.UID
			s.lastSavedRaw = rawStr
			s.cachedCM = created.DeepCopy()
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
		payload.FenceID = fenceID
		raw, merr := json.Marshal(payload)
		if merr != nil {
			return ResultSnapshot{}, fmt.Errorf("encode fenced operator result configmap: %w", merr)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		rawStr := string(raw)
		cm.Data[resultStoreDataKey] = rawStr
		if uerr := s.client.Update(ctx, cm); uerr != nil {
			if apierrors.IsConflict(uerr) {
				continue
			}
			return ResultSnapshot{}, fmt.Errorf("fence operator result configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
		s.mu.Lock()
		s.epoch = newEpoch
		s.fenceID = fenceID
		s.cmUID = cm.UID
		s.lastSavedRaw = rawStr
		s.cachedCM = cm.DeepCopy()
		s.mu.Unlock()
		return ResultSnapshot{Pending: payload.Results, Last: payload.Last}, nil
	}
	return ResultSnapshot{}, fmt.Errorf("fence operator result configmap %s/%s: too many conflicts", s.namespace, s.name)
}

func (s *ConfigMapResultStore) Save(ctx context.Context, snap ResultSnapshot) error {
	return s.saveWithBody(ctx, snap, nil)
}

func (s *ConfigMapResultStore) savePreEncoded(ctx context.Context, snap ResultSnapshot, bodyJSON []byte) error {
	return s.saveWithBody(ctx, snap, bodyJSON)
}

func (s *ConfigMapResultStore) clearCacheIfMatching(epoch int64, fenceID string) {
	s.mu.Lock()
	if s.epoch == epoch && s.fenceID == fenceID {
		s.cachedCM = nil
		s.lastSavedRaw = ""
	}
	s.mu.Unlock()
}

func (s *ConfigMapResultStore) updateCacheIfMatching(epoch int64, fenceID, rawStr string, cm *corev1.ConfigMap) {
	s.mu.Lock()
	if s.epoch == epoch && s.fenceID == fenceID {
		s.lastSavedRaw = rawStr
		if cm != nil {
			s.cachedCM = cm.DeepCopy()
		}
	}
	s.mu.Unlock()
}

func (s *ConfigMapResultStore) saveWithBody(ctx context.Context, snap ResultSnapshot, bodyJSON []byte) error {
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
	myFenceID := s.fenceID
	myUID := s.cmUID
	lastSavedRaw := s.lastSavedRaw
	var cached *corev1.ConfigMap
	if s.cachedCM != nil {
		cached = s.cachedCM.DeepCopy()
	}
	s.mu.Unlock()
	if myEpoch <= 0 || myFenceID == "" {
		return errors.New("operator result store used before Load")
	}
	var (
		raw []byte
		err error
	)
	if len(bodyJSON) > 0 {
		raw, err = assemblePersistedPayload(myEpoch, myFenceID, bodyJSON)
	} else {
		raw, err = marshalResultSnapshot(myEpoch, myFenceID, snap)
	}
	if err != nil {
		return fmt.Errorf("encode operator pending results: %w", err)
	}
	if len(raw) > maxResultStorePayloadBytes {
		return fmt.Errorf("%w: %d bytes > %d", ErrResultStoreQuotaExceeded, len(raw), maxResultStorePayloadBytes)
	}
	rawStr := string(raw)
	saveCtx, cancel := context.WithTimeout(lctx, 5*time.Second)
	defer cancel()
	if cached != nil && cached.ResourceVersion != "" && rawStr != lastSavedRaw {
		if err := saveCtx.Err(); err != nil {
			return err
		}
		if cached.Data == nil {
			cached.Data = map[string]string{}
		}
		cached.Data[resultStoreDataKey] = rawStr
		uerr := s.client.Update(saveCtx, cached)
		if uerr == nil {
			s.updateCacheIfMatching(myEpoch, myFenceID, rawStr, cached)
			return nil
		}
		s.clearCacheIfMatching(myEpoch, myFenceID)
		lastSavedRaw = ""
		if apierrors.IsNotFound(uerr) {
			return fmt.Errorf("%w: configmap %s/%s deleted during update", ErrResultStoreFenced, s.namespace, s.name)
		}
		if !apierrors.IsConflict(uerr) && !apierrors.IsInvalid(uerr) {
			return fmt.Errorf("update operator result configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
	}
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := saveCtx.Err(); err != nil {
			return err
		}
		cm := &corev1.ConfigMap{}
		err := s.reader.Get(saveCtx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, cm)
		if apierrors.IsNotFound(err) {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("%w: configmap %s/%s not found", ErrResultStoreFenced, s.namespace, s.name)
		}
		if err != nil {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("get operator result configmap %s/%s: %w", s.namespace, s.name, err)
		}
		if myUID != "" && cm.UID != myUID {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("%w: configmap UID changed (%s != %s)", ErrResultStoreFenced, cm.UID, myUID)
		}
		cmRaw := cm.Data[resultStoreDataKey]
		if cmRaw == rawStr {
			s.updateCacheIfMatching(myEpoch, myFenceID, rawStr, cm)
			return nil
		}
		if lastSavedRaw == "" || cmRaw != lastSavedRaw {
			existing, derr := decodePersistedOperatorResults([]byte(cmRaw))
			if derr != nil {
				s.clearCacheIfMatching(myEpoch, myFenceID)
				return fmt.Errorf("decode operator result configmap %s/%s before save: %w", s.namespace, s.name, derr)
			}
			if existing.Epoch != myEpoch || existing.FenceID != myFenceID {
				s.clearCacheIfMatching(myEpoch, myFenceID)
				return fmt.Errorf("%w: local (%d/%s) != remote (%d/%s)", ErrResultStoreFenced, myEpoch, myFenceID, existing.Epoch, existing.FenceID)
			}
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[resultStoreDataKey] = rawStr
		if uerr := s.client.Update(saveCtx, cm); uerr != nil {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			if apierrors.IsConflict(uerr) {
				lastSavedRaw = ""
				continue
			}
			if apierrors.IsNotFound(uerr) {
				return fmt.Errorf("%w: configmap %s/%s deleted during update", ErrResultStoreFenced, s.namespace, s.name)
			}
			return fmt.Errorf("update operator result configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
		s.updateCacheIfMatching(myEpoch, myFenceID, rawStr, cm)
		return nil
	}
	return fmt.Errorf("update operator result configmap %s/%s: too many conflicts", s.namespace, s.name)
}
