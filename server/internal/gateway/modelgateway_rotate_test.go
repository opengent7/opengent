package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

// rotStore is an in-memory ModelKeyRotationStore holding each connection's inference key and managed refs; it
// also answers the inference credential (the Routes resolver) from the stored key.
type rotStore struct {
	*probeFake
	mu      sync.Mutex
	keys    map[string]string
	version map[string]time.Time
	refs    map[string][]ManagedRef
	seq     int
	// afterStore runs once a rotated key was stored (to inject a later failure)
	afterStore func()
	// changeDuring changes the stored key right before the rotated key is stored (an admin edit)
	changeDuring bool
	// changeBeforeState replaces the stored key once, after the credential read and before the state read (an
	// admin edit between the two)
	changeBeforeState string
}

func newRotStore(f *probeFake) *rotStore {
	return &rotStore{probeFake: f, keys: map[string]string{}, version: map[string]time.Time{}, refs: map[string][]ManagedRef{}}
}

func (s *rotStore) ModelCredential(_ context.Context, tenantID, providerID, _ string) (modelgateway.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.keys[providerID]
	if tenantID != "tnt_x" || !ok {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return modelgateway.Credential{Value: k}, nil
}

func (s *rotStore) KeyRotationState(_ context.Context, _, providerID string) (KeyRotationState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.keys[providerID]; !ok {
		return KeyRotationState{}, ErrRotationConflict
	}
	if s.changeBeforeState != "" {
		s.keys[providerID], s.version[providerID] = s.changeBeforeState, s.version[providerID].Add(time.Second)
		s.changeBeforeState = ""
	}
	return KeyRotationState{SecretID: "sec_" + providerID, SecretVersion: s.version[providerID], Refs: slices.Clone(s.refs[providerID])}, nil
}

func (s *rotStore) CreateManagedRef(_ context.Context, _, providerID, _ string, ref ManagedRef) (ManagedRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	ref.ID = fmt.Sprintf("mkr_%d", s.seq)
	ref.Seq = int32(len(s.refs[providerID]) + 1) //nolint:gosec // a few refs
	if ref.Origin == domain.ManagedRefIssued {
		ref.Name = domain.ManagedTokenName(providerID, ref.Seq)
	}
	s.refs[providerID] = append(s.refs[providerID], ref)
	return ref, nil
}

func (s *rotStore) UpdateManagedRef(_ context.Context, _ string, ref ManagedRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, refs := range s.refs {
		for i := range refs {
			if refs[i].ID == ref.ID {
				s.refs[p][i].ExternalID, s.refs[p][i].KeyHash, s.refs[p][i].Status = ref.ExternalID, ref.KeyHash, ref.Status
			}
		}
	}
	return nil
}

func (s *rotStore) StoreRotatedKey(_ context.Context, _ string, state KeyRotationState, newRef, oldRef ManagedRef, oldKey, key string) error {
	s.mu.Lock()
	provider := strings.TrimPrefix(state.SecretID, "sec_")
	if s.changeDuring {
		s.version[provider] = s.version[provider].Add(time.Second)
	}
	if !s.version[provider].Equal(state.SecretVersion) || s.keys[provider] != oldKey {
		s.mu.Unlock()
		return ErrRotationConflict
	}
	s.keys[provider], s.version[provider] = key, state.SecretVersion.Add(time.Second)
	for i := range s.refs[provider] {
		switch s.refs[provider][i].ID {
		case newRef.ID:
			s.refs[provider][i].Status, s.refs[provider][i].ExternalID, s.refs[provider][i].KeyHash = domain.ManagedRefActive, newRef.ExternalID, newRef.KeyHash
		case oldRef.ID:
			s.refs[provider][i].Status = domain.ManagedRefRevoking
		}
	}
	after := s.afterStore
	s.afterStore = nil
	s.mu.Unlock()
	if after != nil {
		after()
	}
	return nil
}

func (s *rotStore) key(provider string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys[provider]
}

func (s *rotStore) statuses(provider string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.refs[provider] {
		out = append(out, r.Origin+":"+r.Status)
	}
	return out
}

// TestManagementRotate 覆盖 Gateway 上的托管轮换（op tokens.rotate，PR E.7）：CLIProxyAPI（dedicated）与 New API（self，PAT 有
// api_key:reveal）的完整轮换——当前 Key 登记为 adopted 并在新 Key 验证、存入之后删除，新 Key 为 issued / active；第二次轮换以上一次的
// 新 Key 为当前 Key。中途失败都保持旧 Key 可用并清理新 Key：推理探测不通过（verification_failed）、ETag 一直漂移（backend_precondition）、
// 轮换期间 Key 被修改（connection_changed）、后端版本不是锁定版本（version_mismatch，没有写入）、PAT 没有 reveal（management_forbidden）、
// 找不到当前 Key（old_key_not_found，没有新建）、没有隔离确认（isolation_required，不解密凭据）。删除旧 Key 失败时成功并带警告，下次
// 轮换清理。结果与日志中没有任何 Key。
func TestManagementRotate(t *testing.T) {
	e := newProbeEnv(t)
	const cpaMgmt, cpaOld = "SECRET-ROT-CPA-MGMT", "sk-SECRET-ROT-CPA-OLD" //nolint:gosec // G101: fake test keys
	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{"sk-unrelated-client", cpaOld}, ManagementKey: cpaMgmt, ReloadDelay: 100 * time.Millisecond,
	})
	const napiOld = "napiROTOLDKEY0000000000000000000000000000000SECR" //nolint:gosec // G101: a fake test token
	napi := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-rot", Role: 1}},
		PATs: map[string]newapitest.PAT{
			"nap_ROTFULL":     {UserID: 42, Scopes: []string{"profile:read", "api_key:read", "api_key:write", "api_key:reveal"}},
			"nap_ROTNOREVEAL": {UserID: 42, Scopes: []string{"profile:read", "api_key:read", "api_key:write"}},
		},
		TokenRecords: []newapitest.TokenRecord{{ID: 9, UserID: 42, Name: "og-rot-conn", Key: napiOld, Group: "default", Unlimited: true, ExpiredTime: -1}},
	})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	store := newRotStore(e.fake)
	e.proxy.ModelGateway.Routes = store
	e.proxy.ModelGateway.KeyRotations = store
	e.proxy.ModelGateway.RotationVerifyWindow = 2 * time.Second
	mgmt := &mapManagement{base: parse(napi.URL), keys: map[string]string{"mgw_napi": "nap_ROTFULL", "mgw_napi_noreveal": "nap_ROTNOREVEAL"}}
	cpaMgmtRes := &mapManagement{base: parse(cpa.URL), keys: map[string]string{"mgw_cpa": cpaMgmt}}
	e.proxy.ModelGateway.Management = resolverByProvider{"mgw_cpa": cpaMgmtRes, "mgw_napi": mgmt, "mgw_napi_noreveal": mgmt}
	e.fake.conns["mgw_cpa"] = ModelConnectionProbe{PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL), ManagementScope: "dedicated"}
	for _, id := range []string{"mgw_napi", "mgw_napi_noreveal"} {
		e.fake.conns[id] = ModelConnectionProbe{PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL + "/v1"), ManagementScope: "self"}
	}
	store.keys["mgw_cpa"], store.keys["mgw_napi"], store.keys["mgw_napi_noreveal"] = cpaOld, "sk-"+napiOld, "sk-"+napiOld
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	var bodies []string
	rotate := func(id string, dedicated bool) ManagementResult {
		t.Helper()
		req := manageReq(domain.GatewayManageTokensRotate, id)
		req.OperationID, req.Dedicated = "op_"+id, dedicated
		res, err := c.ManageModelConnection(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		raw, _ := json.Marshal(res)
		bodies = append(bodies, string(raw))
		if res.Rotation == nil {
			t.Fatalf("%s: no rotation outcome %+v", id, res)
		}
		return res
	}

	// 1. CLIProxyAPI: without the control plane's isolation confirmation nothing is decrypted
	if res := rotate("mgw_cpa", false); res.OK || res.ErrorClass != domain.GatewayIsolationRequired || cpaMgmtRes.calls != 0 {
		t.Fatalf("no isolation: %+v", res)
	}
	res := rotate("mgw_cpa", true)
	newKey := store.key("mgw_cpa")
	if !res.OK || res.Rotation.Code != "" || len(res.Rotation.Warnings) != 0 || newKey == cpaOld || !strings.HasPrefix(newKey, "sk-og-") ||
		!slices.Equal(cpa.APIKeys(), []string{"sk-unrelated-client", newKey}) ||
		!slices.Equal(store.statuses("mgw_cpa"), []string{"adopted:revoked", "issued:active"}) {
		t.Fatalf("cpa rotation %+v keys %d statuses %v", res, len(cpa.APIKeys()), store.statuses("mgw_cpa"))
	}
	// a second rotation starts from the first one's key
	if res := rotate("mgw_cpa", true); !res.OK || store.key("mgw_cpa") == newKey || slices.Contains(cpa.APIKeys(), newKey) ||
		!slices.Equal(store.statuses("mgw_cpa"), []string{"adopted:revoked", "issued:revoked", "issued:active"}) {
		t.Fatalf("second rotation %+v statuses %v", res, store.statuses("mgw_cpa"))
	}
	current := store.key("mgw_cpa")

	// 2. failures keep the current key and clean up the new one
	before := cpa.APIKeys()
	cpa.ConflictWrites(3)
	if res := rotate("mgw_cpa", true); res.OK || res.Rotation.Code != domain.GatewayBackendPrecondition || store.key("mgw_cpa") != current ||
		!slices.Equal(cpa.APIKeys(), before) {
		t.Fatalf("etag drift %+v", res)
	}
	cpa.ConflictWrites(0)
	store.changeDuring = true
	if res := rotate("mgw_cpa", true); res.OK || res.Rotation.Code != domain.RotationConnectionChanged || store.key("mgw_cpa") != current ||
		!slices.Equal(cpa.APIKeys(), before) {
		t.Fatalf("connection changed %+v", res)
	}
	store.changeDuring = false
	// the key edited between the credential read and the state read: the version matches, the key does not
	store.changeBeforeState = "sk-SECRET-admin-edit"
	if res := rotate("mgw_cpa", true); res.OK || res.Rotation.Code != domain.RotationConnectionChanged || store.key("mgw_cpa") != "sk-SECRET-admin-edit" ||
		!slices.Equal(cpa.APIKeys(), before) {
		t.Fatalf("edited between reads %+v", res)
	}
	store.keys["mgw_cpa"] = current
	slow := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{cpaOld}, ManagementKey: cpaMgmt, ReloadDelay: time.Hour})
	e.fake.conns["mgw_cpa_slow"] = ModelConnectionProbe{PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(slow.URL), ManagementScope: "dedicated"}
	store.keys["mgw_cpa_slow"] = cpaOld
	e.proxy.ModelGateway.Management = resolverByProvider{
		"mgw_cpa": cpaMgmtRes, "mgw_napi": mgmt, "mgw_napi_noreveal": mgmt,
		"mgw_cpa_slow": &mapManagement{base: parse(slow.URL), keys: map[string]string{"mgw_cpa_slow": cpaMgmt}},
	}
	if res := rotate("mgw_cpa_slow", true); res.OK || res.Rotation.Code != domain.RotationVerificationFailed || store.key("mgw_cpa_slow") != cpaOld ||
		!slices.Equal(slow.APIKeys(), []string{cpaOld}) || !slices.Contains(store.statuses("mgw_cpa_slow"), "issued:failed") {
		t.Fatalf("verification %+v keys %v statuses %v", res, len(slow.APIKeys()), store.statuses("mgw_cpa_slow"))
	}
	// removing the old key fails: the rotation still succeeds, with a warning; the next rotation cleans it up
	store.afterStore = func() { cpa.FailConfigWrite(http.StatusInternalServerError) }
	res = rotate("mgw_cpa", true)
	if !res.OK || !slices.Equal(res.Rotation.Warnings, []string{domain.RotationWarnOldKeyNotRevoked}) || !slices.Contains(cpa.APIKeys(), current) {
		t.Fatalf("old key not revoked %+v", res)
	}
	if res := rotate("mgw_cpa", true); !res.OK || res.Rotation.Cleaned != 1 || slices.Contains(cpa.APIKeys(), current) || len(cpa.APIKeys()) != 2 {
		t.Fatalf("cleanup on the next rotation %+v (%d keys)", res, len(cpa.APIKeys()))
	}
	// the old key's removal fails again and it is put back in use: the next rotation takes it as the current key
	// (never removed before its successor is stored), then removes it
	prev := store.key("mgw_cpa")
	store.afterStore = func() { cpa.FailConfigWrite(http.StatusInternalServerError) }
	if res := rotate("mgw_cpa", true); !res.OK || !slices.Contains(cpa.APIKeys(), prev) {
		t.Fatalf("old key not revoked again %+v", res)
	}
	store.keys["mgw_cpa"] = prev
	refs := len(store.statuses("mgw_cpa"))
	if res := rotate("mgw_cpa", true); !res.OK || res.Rotation.Cleaned != 0 || store.key("mgw_cpa") == prev || slices.Contains(cpa.APIKeys(), prev) ||
		len(store.statuses("mgw_cpa")) != refs+1 || !slices.Contains(store.statuses("mgw_cpa"), "issued:detached") {
		t.Fatalf("reinstated key %+v statuses %v", res, store.statuses("mgw_cpa"))
	}
	// a key the backend does not have: nothing is created
	store.keys["mgw_cpa"] = "sk-not-on-the-backend"
	n := len(store.statuses("mgw_cpa"))
	if res := rotate("mgw_cpa", true); res.OK || res.Rotation.Code != domain.RotationOldKeyNotFound || len(store.statuses("mgw_cpa")) != n {
		t.Fatalf("old key not found %+v", res)
	}
	// a backend reporting another version: no write at all
	other := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{cpaOld}, ManagementKey: cpaMgmt, Version: "v8.0.37"})
	e.fake.conns["mgw_cpa_v"] = ModelConnectionProbe{PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(other.URL), ManagementScope: "dedicated"}
	store.keys["mgw_cpa_v"] = cpaOld
	e.proxy.ModelGateway.Management = resolverByProvider{"mgw_cpa_v": &mapManagement{base: parse(other.URL), keys: map[string]string{"mgw_cpa_v": cpaMgmt}}, "mgw_napi": mgmt, "mgw_napi_noreveal": mgmt}
	if res := rotate("mgw_cpa_v", true); res.OK || res.Rotation.Code != domain.RotationVersionMismatch {
		t.Fatalf("version mismatch %+v", res)
	}
	for _, r := range other.ManagementRequests() {
		if r.Method != http.MethodGet {
			t.Fatalf("a write despite the version mismatch: %s %s", r.Method, r.Path)
		}
	}

	// 3. New API: the PAT with api_key:reveal rotates; the old token is deleted, the new one copies its settings
	res = rotate("mgw_napi", false)
	if !res.OK || store.key("mgw_napi") == "sk-"+napiOld || !slices.Equal(store.statuses("mgw_napi"), []string{"adopted:revoked", "issued:active"}) {
		t.Fatalf("new api rotation %+v statuses %v", res, store.statuses("mgw_napi"))
	}
	var names []string
	for _, r := range napi.TokenRecords() {
		names = append(names, r.Name+"/"+r.Group)
		if "sk-"+r.Key != store.key("mgw_napi") {
			t.Fatalf("token %s does not hold the stored key", r.Name)
		}
	}
	if !slices.Equal(names, []string{"opengent-mgw_napi-2/default"}) {
		t.Fatalf("tokens %v", names)
	}
	// the current token recorded by ID only (its key never revealed) and left for cleanup: it is the current key,
	// not cleaned up before its successor is stored
	store.mu.Lock()
	for i, r := range store.refs["mgw_napi"] {
		if r.Status == domain.ManagedRefActive {
			store.refs["mgw_napi"][i].KeyHash, store.refs["mgw_napi"][i].Status = "", domain.ManagedRefCleanupPending
		}
	}
	store.mu.Unlock()
	refs = len(store.statuses("mgw_napi"))
	if res := rotate("mgw_napi", false); !res.OK || res.Rotation.Cleaned != 0 || len(store.statuses("mgw_napi")) != refs+1 || len(napi.TokenRecords()) != 1 {
		t.Fatalf("token recorded by ID %+v statuses %v", res, store.statuses("mgw_napi"))
	}
	// without api_key:reveal: the new token is created, the reveal refused, the token removed; the old key stays
	store.keys["mgw_napi_noreveal"] = store.key("mgw_napi")
	res = rotate("mgw_napi_noreveal", false)
	if res.OK || res.Rotation.Code != domain.GatewayManagementForbidden || len(napi.TokenRecords()) != 1 || store.key("mgw_napi_noreveal") != store.key("mgw_napi") {
		t.Fatalf("no reveal %+v (%d tokens)", res, len(napi.TokenRecords()))
	}
	for _, r := range napi.ManagementRequests() {
		if !newapi.New(connector.Options{}).AllowedEndpoint(r.Method, r.Path) {
			t.Fatalf("New API saw %s %s", r.Method, r.Path)
		}
	}
	for _, r := range cpa.ManagementRequests() {
		if !cliproxyapi.New(connector.Options{}).AllowedEndpoint(r.Method, r.Path) {
			t.Fatalf("CLIProxyAPI saw %s %s", r.Method, r.Path)
		}
	}
	all := strings.Join(bodies, "\n") + e.logs.String()
	for _, s := range []string{"SECRET", "sk-og-", napiOld, store.key("mgw_napi"), "nap_ROT", cpa.URL, napi.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into results or logs", s)
		}
	}
	if !strings.Contains(e.logs.String(), "rotation_code") {
		t.Fatal("no rotation log line")
	}
}

// resolverByProvider dispatches the management credential by connection.
type resolverByProvider map[string]*mapManagement

func (r resolverByProvider) ModelManagementCredential(ctx context.Context, tenantID, providerID string) (ManagementCredential, error) {
	m, ok := r[providerID]
	if !ok {
		return ManagementCredential{}, ErrManagementNotConfigured
	}
	return m.ModelManagementCredential(ctx, tenantID, providerID)
}

// TestManagedRefHolds 覆盖托管对象与后端当前 Key 的对应：Key 摘要相同；登记时还没有摘要的按后端 ID 且名称相同（只有 ID 相同可能是
// 连接改指向的另一个后端上的对象）。
func TestManagedRefHolds(t *testing.T) {
	cur := modelgateway.BackendTokenRef{ExternalID: "7", KeyHash: "h1", Name: "opengent-mgw_x-2"}
	for _, tc := range []struct {
		name string
		ref  ManagedRef
		want bool
	}{
		{"same digest", ManagedRef{KeyHash: "h1"}, true},
		{"other digest, same ID", ManagedRef{KeyHash: "h2", ExternalID: "7", Name: "opengent-mgw_x-2"}, false},
		{"no digest, same ID and name", ManagedRef{ExternalID: "7", Name: "opengent-mgw_x-2"}, true},
		{"no digest, same ID, other name", ManagedRef{ExternalID: "7", Name: "opengent-mgw_x-1"}, false},
		{"no digest, other ID", ManagedRef{ExternalID: "8", Name: "opengent-mgw_x-2"}, false},
		{"nothing recorded", ManagedRef{}, false},
	} {
		if got := tc.ref.holds(cur); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	if (ManagedRef{}).holds(modelgateway.BackendTokenRef{}) {
		t.Error("empty current key")
	}
}
