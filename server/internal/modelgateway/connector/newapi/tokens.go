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

const (
	TokenSearchPath = "/api/token/search" //nolint:gosec // G101: an endpoint path, not a credential
	TokenCreatePath = "/api/token/"       //nolint:gosec // G101: an endpoint path, not a credential
	TokenKeyPath    = "/api/token/" + connector.IDSegment + "/key"
	TokenDeletePath = "/api/token/" + connector.IDSegment
)

// New API AddToken 令牌名称长度上限。
const maxTokenName = 50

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

// 复现 New API model.MaskTokenKey（输入不含 sk- 前缀）。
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

func rawKey(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "sk-") }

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

// 通过推理令牌自身调 /api/usage/token/ 取名称，绝不将令牌明文放入查询串。
func tokenName(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (string, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet, Path: "/api/usage/token/", Header: connector.BearerHeader(modelgateway.Credential{Value: current.Value}),
	})
	if err != nil {
		var me *modelgateway.Error
		if errors.As(err, &me) && me.StatusCode == http.StatusUnauthorized {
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

// 复用同名既有令牌（上次中断遗留）或按原配置新建，先由 Host 记录 ID 再 reveal 明文，
// 并清理同保留名的多余残留令牌。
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

// 无 ID（中断残留）时按保留名全删；有 ID 须名与 ID 匹配，若后端改名则须按 ID 验明密钥摘要一致方可删除，
// 否则返回 backend_precondition 避免误删他人令牌。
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

// New API 对不存在或 DB 错误均返 200 success:false：仅 GORM "record not found" 视作已吊销，其余按 upstream_http 报错。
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

var ErrTokenRenamed = errors.New("the recorded token was renamed on the backend and its key cannot be confirmed")

// 用不存在的 ID 0 探测 api_key:reveal（不会泄露真实密钥）：403 为缺权，200 success:false 为有权，瞬时错误直接上抛。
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
