package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 托管轮换推理令牌（tokens.issue，self 级别，PR E.7；产品决定 159：PAT 必须另勾 api_key:reveal）。依据 v1.0.0-rc.44（633b4c5b190d）的
// 源码（router/api-router.go 的 tokenRoute：UserAuth + TokenOperationAudit；controller/token.go；middleware/access_token_routes.go）：
//
//   - GET /api/token/search?keyword=<名称>&p=&page_size=（api_key:read，SearchRateLimit）：PAT 所属用户的令牌，name 按 LIKE 精确匹配
//     （不含 % 时），按 id 倒序；每项是 model.Token 去掉 Key 原文（key 为 MaskTokenKey：前 4 位 + 10 个 * + 后 4 位）。
//   - POST /api/token/（api_key:write）：正文是 model.Token 的字段与 auto_groups；成功只回 {"success":true}，不回 ID 与 Key——新令牌的 ID 按
//     名称搜索得到。名称最长 50 个字符；用户的令牌数达到上限、额度超出范围等为 200 {"success":false}。
//   - POST /api/token/:id/key（api_key:reveal，CriticalRateLimit）：回 {"data":{"key":<不带 sk- 的 Key>}}；令牌不存在为 200
//     {"success":false}。缺少 scope 时 UserAuth 在进入 handler 之前 403 ACCESS_TOKEN_SCOPE_DENIED。
//   - DELETE /api/token/:id（api_key:write）：只删 PAT 所属用户的令牌（GetTokenByIds）。
//   - 连接当前推理令牌的名称从推理令牌自己的 GET /api/usage/token/ 读取（data.name），不在查询串中发送 Key。
//
// 只在本次调用的内存中处理 Key（新令牌的明文与当前令牌用于比对脱敏值）；名称、ID 与设置之外的字段丢弃。每次写入前检查
// X-New-Api-Version（D7）。

// 令牌端点。
const (
	// TokenSearchPath 是按名称搜索 PAT 所属用户令牌的端点。
	TokenSearchPath = "/api/token/search" //nolint:gosec // G101: an endpoint path, not a credential
	// TokenCreatePath 是创建继任推理令牌的端点。
	TokenCreatePath = "/api/token/" //nolint:gosec // G101: an endpoint path, not a credential
	// TokenKeyPath 是读取单个令牌明文的路径模板，要求 api_key:reveal scope。
	TokenKeyPath = "/api/token/" + connector.IDSegment + "/key"
	// TokenDeletePath 是撤销单个托管令牌的路径模板。
	TokenDeletePath = "/api/token/" + connector.IDSegment
)

// maxTokenName 是 New API 令牌名称的长度上限（AddToken）。
const maxTokenName = 50

// tokenItem is the part of a searched token OpenGent keeps: the identifiers, the masked key (to find the
// connection's own token) and the settings a successor copies.
type tokenItem struct {
	ID                 int64           `json:"id"`
	Name               string          `json:"name"`
	Key                string          `json:"key"`
	ExpiredTime        int64           `json:"expired_time"`
	RemainQuota        int64           `json:"remain_quota"`
	UnlimitedQuota     bool            `json:"unlimited_quota"`
	ModelLimitsEnabled bool            `json:"model_limits_enabled"`
	ModelLimits        string          `json:"model_limits"`
	AllowIps           *string         `json:"allow_ips"`
	Group              string          `json:"group"`
	CrossGroupRetry    bool            `json:"cross_group_retry"`
	AutoGroups         json.RawMessage `json:"auto_groups"`
}

// template is the creation body a successor of the token gets (everything but the name).
func (it tokenItem) template() []byte {
	body := map[string]any{
		"expired_time": it.ExpiredTime, "remain_quota": it.RemainQuota, "unlimited_quota": it.UnlimitedQuota,
		"model_limits_enabled": it.ModelLimitsEnabled, "model_limits": it.ModelLimits, "group": it.Group,
		"cross_group_retry": it.CrossGroupRetry,
	}
	if it.AllowIps != nil {
		body["allow_ips"] = *it.AllowIps
	}
	if len(it.AutoGroups) > 0 && string(it.AutoGroups) != "null" {
		body["auto_groups"] = it.AutoGroups
	}
	b, _ := json.Marshal(body)
	return b
}

// maskKey follows model.MaskTokenKey on a key without its "sk-" prefix.
func maskKey(key string) string {
	switch {
	case key == "":
		return ""
	case len(key) <= 4:
		return strings.Repeat("*", len(key))
	case len(key) <= 8:
		return key[:2] + "****" + key[len(key)-2:]
	}
	return key[:4] + "**********" + key[len(key)-4:]
}

// rawKey is the token key as New API stores it (no "sk-" prefix).
func rawKey(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "sk-") }

// searchTokens reads the PAT's user's tokens named name (exact match) and the backend version.
func searchTokens(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, name string) ([]tokenItem, string, error) {
	dec, version, err := selfGet(ctx, c, t, TokenSearchPath, url.Values{"keyword": {name}, "p": {"1"}, "page_size": {"100"}})
	if err != nil {
		return nil, "", err
	}
	var page struct {
		Items []tokenItem `json:"items"`
	}
	if err := bad(dec.Decode(&page)); err != nil {
		return nil, "", err
	}
	out := page.Items[:0]
	for _, it := range page.Items {
		if it.ID > 0 && it.Name == name {
			out = append(out, it)
		}
	}
	return out, version, nil
}

// apiWrite sends a JSON write with the PAT and checks {"success":true}; a 200 success:false is upstream_http.
func apiWrite(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, method, path string, body []byte) (json.RawMessage, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: method, Path: path, Header: connector.BearerHeader(t.Credential), Body: body})
	if err != nil {
		return nil, "", err
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(res.Body, &env) != nil || !env.Success {
		return nil, res.Header.Get(VersionHeader), modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return env.Data, res.Header.Get(VersionHeader), nil
}

// tokenName reads the name of the inference token current from its own usage read (GET /api/usage/token/, the
// token's credential; the key never goes into a query string) and the backend version of that reply.
func tokenName(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (string, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet, Path: "/api/usage/token/", Header: connector.BearerHeader(modelgateway.Credential{Value: current.Value}),
	})
	if err != nil {
		var me *modelgateway.Error
		if errors.As(err, &me) && me.StatusCode == http.StatusUnauthorized {
			// the inference token itself is unknown or disabled on this backend
			return "", "", modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenNotFound)
		}
		return "", "", err
	}
	var usage struct {
		Data *struct {
			Object string `json:"object"`
			Name   string `json:"name"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &usage) != nil || usage.Data == nil || usage.Data.Object != "token_usage" {
		return "", res.Header.Get(VersionHeader), modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return usage.Data.Name, res.Header.Get(VersionHeader), nil
}

// currentToken finds the connection's inference token: its name from the token's own usage read, then the PAT's
// user's token with that name whose masked key matches. Read only; the version gate first.
func currentToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (modelgateway.BackendTokenRef, error) {
	name, version, err := tokenName(ctx, c, t, current)
	if version != "" || err == nil {
		if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
			return modelgateway.BackendTokenRef{}, err
		}
	}
	if err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	items, version, err := searchTokens(ctx, c, t, name)
	if err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	key := rawKey(current.Value)
	var found []tokenItem
	for _, it := range items {
		if it.Key == maskKey(key) {
			found = append(found, it)
		}
	}
	switch len(found) {
	case 0:
		return modelgateway.BackendTokenRef{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenNotFound)
	case 1:
	default:
		return modelgateway.BackendTokenRef{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenAmbiguous)
	}
	return modelgateway.BackendTokenRef{
		ExternalID: strconv.FormatInt(found[0].ID, 10), Name: found[0].Name, KeyHash: modelgateway.ManagedKeyHash(t.KeySalt, key),
		Template: found[0].template(),
	}, nil
}

// issueToken creates the successor token (like's settings, the given name), finds its ID by name and has the Host
// record it, then reveals its key (api_key:reveal). A token already carrying the name (an interrupted creation of
// the same managed ref) is used instead of creating another; extra ones with the reserved name are deleted.
func issueToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, name string, like modelgateway.BackendTokenRef, record func(modelgateway.BackendTokenRef) error) (modelgateway.BackendTokenRef, modelgateway.Credential, error) {
	fail := func(err error) (modelgateway.BackendTokenRef, modelgateway.Credential, error) {
		return modelgateway.BackendTokenRef{Name: name}, modelgateway.Credential{}, err
	}
	if len(name) > maxTokenName {
		return fail(modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil))
	}
	items, version, err := searchTokens(ctx, c, t, name)
	if err != nil {
		return fail(err)
	}
	if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
		return fail(err)
	}
	if len(items) == 0 {
		// Keep the original JSON numbers: decoding into any rounds int64 settings through float64.
		body := map[string]json.RawMessage{}
		if len(like.Template) > 0 {
			if json.Unmarshal(like.Template, &body) != nil || body == nil {
				return fail(modelgateway.NewError(modelgateway.ErrorInternal, 0, nil))
			}
		}
		encodedName, err := json.Marshal(name)
		if err != nil {
			return fail(modelgateway.NewError(modelgateway.ErrorInternal, 0, nil))
		}
		body["name"] = encodedName
		raw, err := json.Marshal(body)
		if err != nil {
			return fail(modelgateway.NewError(modelgateway.ErrorInternal, 0, nil))
		}
		if _, _, err := apiWrite(ctx, c, t, http.MethodPost, TokenCreatePath, raw); err != nil {
			return fail(err)
		}
		if items, _, err = searchTokens(ctx, c, t, name); err != nil {
			return fail(err)
		}
		if len(items) == 0 {
			return fail(modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil))
		}
	}
	// the newest one (search is id desc); others with the reserved name are leftovers
	keep := items[0]
	ref := modelgateway.BackendTokenRef{ExternalID: strconv.FormatInt(keep.ID, 10), Name: name}
	if err := record(ref); err != nil {
		return ref, modelgateway.Credential{}, err
	}
	for _, it := range items[1:] {
		if _, _, err := apiWrite(ctx, c, t, http.MethodDelete, "/api/token/"+strconv.FormatInt(it.ID, 10), nil); err != nil {
			return ref, modelgateway.Credential{}, err
		}
	}
	data, _, err := apiWrite(ctx, c, t, http.MethodPost, "/api/token/"+ref.ExternalID+"/key", nil)
	if err != nil {
		return ref, modelgateway.Credential{}, err
	}
	var revealed struct {
		Key string `json:"key"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if dec.Decode(&revealed) != nil || revealed.Key == "" || maskKey(revealed.Key) != keep.Key {
		return ref, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	ref.KeyHash = modelgateway.ManagedKeyHash(t.KeySalt, revealed.Key)
	return ref, modelgateway.Credential{Value: "sk-" + revealed.Key}, nil
}

// revokeToken deletes the managed token: it looks the name up first (the token must still carry the recorded
// name and ID; a ref without an ID — an interrupted creation — deletes every token with its reserved name). A
// recorded ID no longer under the name is read by ID: gone is revoked; renamed on the backend, it is deleted only
// when its key is the recorded one, else backend_precondition (the ref stays pending for the next rotation).
func revokeToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error {
	if ref.Name == "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	items, version, err := searchTokens(ctx, c, t, ref.Name)
	if err != nil {
		return err
	}
	if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
		return err
	}
	matched := false
	for _, it := range items {
		id := strconv.FormatInt(it.ID, 10)
		if ref.ExternalID != "" && id != ref.ExternalID {
			continue
		}
		matched = true
		if _, _, err := apiWrite(ctx, c, t, http.MethodDelete, "/api/token/"+id, nil); err != nil {
			return err
		}
	}
	if matched || ref.ExternalID == "" {
		return nil
	}
	return revokeRenamed(ctx, c, t, ref)
}

// revokeRenamed handles a recorded token not found under its name: POST /api/token/:id/key answers 200
// success:false with GORM's "record not found" when the PAT's user has no token with that ID (revoked; any other
// failure, e.g. a database error, also comes as 200 success:false and is upstream_http), else its key, which must
// hash to the recorded one before the token is deleted.
func revokeRenamed(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error {
	if _, err := strconv.ParseInt(ref.ExternalID, 10, 64); err != nil {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodPost, Path: "/api/token/" + ref.ExternalID + "/key", Header: connector.BearerHeader(t.Credential)})
	if err != nil {
		return err
	}
	var env struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
		Data    *struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	switch {
	case json.Unmarshal(res.Body, &env) != nil || env.Success == nil:
		return modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	case !*env.Success && strings.Contains(strings.ToLower(env.Message), "record not found"):
		return nil
	case !*env.Success:
		return modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	case env.Data == nil || env.Data.Key == "":
		return modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	case ref.KeyHash == "" || modelgateway.ManagedKeyHash(t.KeySalt, rawKey(env.Data.Key)) != ref.KeyHash:
		return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, 0, ErrTokenRenamed)
	}
	_, _, err = apiWrite(ctx, c, t, http.MethodDelete, "/api/token/"+ref.ExternalID, nil)
	return err
}

// ErrTokenRenamed 表示登记的令牌在 New API 上已改名，且无法确认它仍是登记的 Key，撤销不删除它。
var ErrTokenRenamed = errors.New("the recorded token was renamed on the backend and its key cannot be confirmed")

// probeReveal reports whether the PAT has api_key:reveal: POST /api/token/0/key never reveals anything (no token
// has ID 0; the handler answers 200 success:false) while a PAT without the scope is refused before it (403). Any
// other failure is returned: a transient one must not be recorded as a missing grant.
func probeReveal(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (bool, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodPost, Path: "/api/token/0/key", Header: connector.BearerHeader(t.Credential)})
	if err != nil {
		var me *modelgateway.Error
		if errors.As(err, &me) && me.StatusCode == http.StatusForbidden {
			return false, nil
		}
		return false, err
	}
	var env struct {
		Success *bool `json:"success"`
	}
	if json.Unmarshal(res.Body, &env) != nil || env.Success == nil {
		return false, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return !*env.Success, nil
}
