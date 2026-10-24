//go:build integration

package newapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
)

// TestRealNewAPIManagementSmoke 是 inference 级别管理读取对真实 New API v1.0.0-rc.44 的冒烟（默认跳过，启动方式同 TestRealNewAPISmoke，
// OPENGENT_NEWAPI_SMOKE_URL）：测试经控制台接口建两个推理令牌——额度 5000 点、名称带 SECRET_ 标记的有限令牌与无限令牌——再由 connector
// 只用推理令牌读 GET /api/usage/token/。核对：额度数字、无限额度、过期时间、X-New-Api-Version 报告的版本与锁定版本一致（没有警告）、
// 令牌名称不在结果中；被删除的令牌 401 → management_forbidden。
func TestRealNewAPIManagementSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_NEWAPI_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_NEWAPI_SMOKE_URL is not set (real New API smoke)")
	}
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin := newAPIAdmin(ctx, t, raw)
	suffix := fmt.Sprint(time.Now().UnixNano())
	expires := time.Now().Add(72 * time.Hour).Unix()
	limited := "SECRET_og-mgmt-limited-" + suffix
	admin.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": limited, "remain_quota": 5000, "expired_time": expires})
	unlimited := "og-mgmt-unlimited-" + suffix
	admin.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": unlimited, "unlimited_quota": true, "expired_time": -1})
	var list struct {
		Data struct {
			Items []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(admin.do(ctx, t, http.MethodGet, "/api/token/?p=1&page_size=100", nil), &list)
	reveal := func(name string) (int, string) {
		for _, it := range list.Data.Items {
			if it.Name == name {
				var k struct {
					Data struct {
						Key string `json:"key"`
					} `json:"data"`
				}
				_ = json.Unmarshal(admin.do(ctx, t, http.MethodPost, fmt.Sprintf("/api/token/%d/key", it.ID), nil), &k)
				return it.ID, "sk-" + k.Data.Key
			}
		}
		t.Fatalf("token %q not found", name)
		return 0, ""
	}
	limitedID, limitedKey := reveal(limited)
	_, unlimitedKey := reveal(unlimited)

	conn := newapi.New(connector.Options{})
	target := func(key string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key}}
	}
	q, err := conn.ReadQuota(ctx, target(limitedKey))
	if err != nil {
		t.Fatalf("limited token: %v", err)
	}
	t.Logf("limited token quota: %+v", q)
	if q.Scope != "token" || q.Unit != "quota_points" || q.Unlimited || q.Limit != "5000" || q.Remaining != "5000" || q.Used != "0" ||
		q.ExpiresAt == nil || q.ExpiresAt.Unix() != expires {
		t.Fatalf("limited token quota %+v", q)
	}
	if len(q.Warnings) != 0 {
		t.Errorf("New API reported version %q (locked %s)", q.BackendVersion, newapi.BackendVersion)
	}
	q, err = conn.ReadQuota(ctx, target(unlimitedKey))
	if err != nil || !q.Unlimited || q.Limit != "" || q.ExpiresAt != nil {
		t.Fatalf("unlimited token: %+v %v", q, err)
	}
	t.Logf("unlimited token quota: %+v", q)
	out, _ := json.Marshal(q)
	if strings.Contains(string(out), "SECRET_") || strings.Contains(string(out), "og-mgmt") {
		t.Fatalf("the token name reached the result: %s", out)
	}
	admin.do(ctx, t, http.MethodDelete, fmt.Sprintf("/api/token/%d", limitedID), nil)
	if _, err := conn.ReadQuota(ctx, target(limitedKey)); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("deleted token: %v", err)
	}
}
