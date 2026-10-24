package cliproxyapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 托管轮换推理 Key（tokens.issue，dedicated，PR E.7）。依据 v8.0.36（20c9095cac08）的源码：
//
//   - GET /v8/management/config/access/api-keys（ConfigV8，管理密钥）：回复客户端推理 Key 列表（access.api-keys，字符串数组）与强 ETag
//     （配置文件字节的 SHA-256）；路径不存在时 404。
//   - PUT 同一路径，正文为整个 JSON 数组（列表整体替换，"Lists are replaced whole"），带 If-Match：ETag 不是当前版本时 412
//     （precondition_failed，不写入）；成功 200 并带新的 ETag。保存后配置异步重新加载（reloadConfigAfterManagementSaveAsync），新 Key
//     在几百毫秒内生效，Host 的推理探测按此重试。
//   - access.api-keys 为空时 config-access 不注册（推理接口不再校验 Key）：这里从不写入空列表。
//
// 写入只改列表中 Host 登记过的项（按 ManagedKeyHash 比较），其余 Key 原样保留、顺序不变；列表中的 Key 只在本次调用的内存中比较，
// 不记录、不返回。每次写入前读取 X-CPA-VERSION，不是锁定版本时拒绝（D7）。

// APIKeysPath 是客户端推理 Key 列表（access.api-keys）的 v8 配置端点。
const APIKeysPath = "/v8/management/config/access/api-keys" //nolint:gosec // G101: an endpoint path, not a credential

// etagAttempts 是 ETag 漂移（412）后重新读取再写入的次数上限。
const etagAttempts = 3

// errEmptyKeyList refuses a write that would leave access.api-keys empty (CLIProxyAPI then stops checking keys).
var errEmptyKeyList = errors.New("refusing to write an empty access.api-keys list")

// errETagDrift is the configuration changing under every attempt (412 each time).
var errETagDrift = errors.New("the CLIProxyAPI configuration kept changing (412)")

// apiKeys reads access.api-keys with its ETag and the backend version. A missing list is empty (404); every entry
// must be a string and the reply must carry a strong ETag, otherwise the shape is unexpected (upstream_http) and
// nothing is written.
func apiKeys(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) ([]string, string, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: APIKeysPath, Header: connector.BearerHeader(t.Credential)})
	var me *modelgateway.Error
	if errors.As(err, &me) && me.StatusCode == http.StatusNotFound {
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	var keys []string
	etag := res.Header.Get("ETag")
	if json.Unmarshal(res.Body, &keys) != nil || len(etag) < 3 || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		return nil, "", "", modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return keys, etag, res.Header.Get(VersionHeader), nil
}

// putAPIKeys replaces access.api-keys if the configuration is still at etag.
func putAPIKeys(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, keys []string, etag string) error {
	if len(keys) == 0 {
		return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, 0, errEmptyKeyList)
	}
	body, err := json.Marshal(keys)
	if err != nil {
		return modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	h := connector.BearerHeader(t.Credential)
	h.Set("If-Match", etag)
	_, err = c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodPut, Path: APIKeysPath, Header: h, Body: body})
	return err
}

// preconditionFailed reports a 412 (the configuration changed since it was read).
func preconditionFailed(err error) bool {
	var me *modelgateway.Error
	return errors.As(err, &me) && me.StatusCode == http.StatusPreconditionFailed
}

// currentToken finds the connection's inference key in access.api-keys (read only; the version gate first).
func currentToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (modelgateway.BackendTokenRef, error) {
	keys, _, version, err := apiKeys(ctx, c, t)
	if err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	want := strings.TrimSpace(current.Value)
	for _, k := range keys {
		if strings.TrimSpace(k) == want {
			return modelgateway.BackendTokenRef{KeyHash: modelgateway.ManagedKeyHash(t.KeySalt, want)}, nil
		}
	}
	return modelgateway.BackendTokenRef{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenNotFound)
}

// keyAlphabet is the alphabet of generated client keys.
const keyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// newClientKey generates a client key: "sk-og-" and 48 random alphanumerics (about 285 bits).
func newClientKey() (string, error) {
	var b strings.Builder
	b.WriteString("sk-og-")
	limit := big.NewInt(int64(len(keyAlphabet)))
	for range 48 {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		b.WriteByte(keyAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// issueToken generates a client key, has the Host record its hash, then appends it to access.api-keys with
// If-Match (re-reading after a 412). The name is OpenGent's only (CLIProxyAPI keys have none).
func issueToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, name string, _ modelgateway.BackendTokenRef, record func(modelgateway.BackendTokenRef) error) (modelgateway.BackendTokenRef, modelgateway.Credential, error) {
	key, err := newClientKey()
	if err != nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	ref := modelgateway.BackendTokenRef{KeyHash: modelgateway.ManagedKeyHash(t.KeySalt, key), Name: name}
	if err := record(ref); err != nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, err
	}
	for range etagAttempts {
		keys, etag, version, err := apiKeys(ctx, c, t)
		if err != nil {
			return ref, modelgateway.Credential{}, err
		}
		if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
			return ref, modelgateway.Credential{}, err
		}
		if etag == "" {
			return ref, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenNotFound)
		}
		err = putAPIKeys(ctx, c, t, append(keys, key), etag)
		switch {
		case err == nil:
			return ref, modelgateway.Credential{Value: key}, nil
		case !preconditionFailed(err):
			return ref, modelgateway.Credential{}, err
		}
	}
	return ref, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorBackendPrecondition, http.StatusPreconditionFailed, errETagDrift)
}

// revokeToken removes the entries whose hash is ref's from access.api-keys with If-Match (re-reading after a
// 412); a key no longer listed is already revoked.
func revokeToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error {
	if ref.KeyHash == "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	for range etagAttempts {
		keys, etag, version, err := apiKeys(ctx, c, t)
		if err != nil {
			return err
		}
		if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
			return err
		}
		kept := make([]string, 0, len(keys))
		for _, k := range keys {
			if modelgateway.ManagedKeyHash(t.KeySalt, strings.TrimSpace(k)) != ref.KeyHash {
				kept = append(kept, k)
			}
		}
		if len(kept) == len(keys) {
			return nil
		}
		err = putAPIKeys(ctx, c, t, kept, etag)
		switch {
		case err == nil:
			return nil
		case !preconditionFailed(err):
			return err
		}
	}
	return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, http.StatusPreconditionFailed, errETagDrift)
}
