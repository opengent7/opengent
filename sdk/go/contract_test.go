package opengent

// 契约测试：对运行中的平台执行 sdk/testdata/contract.json 中的用例（AGENTS.md §7）。需要环境变量 OPENGENT_BASE_URL 与
// OPENGENT_CONTRACT_STATE（e2e 状态文件路径，scripts/e2e-m1a.sh 生成）；未设置时跳过。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

type contractCase struct {
	Name      string                    `json:"name"`
	As        string                    `json:"as"`
	Tenant    string                    `json:"tenant"`
	Operation string                    `json:"operation"`
	Args      map[string]map[string]any `json:"args"`
	Expect    struct {
		OK     bool     `json:"ok"`
		Has    []string `json:"has"`
		Error  string   `json:"error"`
		Status int      `json:"status"`
	} `json:"expect"`
}

func TestContract(t *testing.T) {
	statePath := os.Getenv("OPENGENT_CONTRACT_STATE")
	if statePath == "" || os.Getenv("OPENGENT_BASE_URL") == "" {
		t.Skip("OPENGENT_CONTRACT_STATE and OPENGENT_BASE_URL are not set")
	}
	var state map[string]string
	readJSON(t, statePath, &state)
	var file struct {
		Cases []contractCase `json:"cases"`
	}
	readJSON(t, "../testdata/contract.json", &file)
	ctx := context.Background()
	clients := map[string]*Client{}
	clientFor := func(who, tenant string) *Client {
		if tenant == "$tenant" {
			tenant = state["tenant"]
		}
		key := who + ":" + tenant
		if c, ok := clients[key]; ok {
			return c
		}
		c, err := New(Options{Tenant: tenant})
		if err != nil {
			t.Fatal(err)
		}
		c.SetTokens(Tokens{}) // 不使用环境变量中的 API Key，以用户身份登录
		if _, err := c.Login(ctx, state[who+"_email"], state[who+"_password"]); err != nil {
			t.Fatalf("login %s: %v", who, err)
		}
		clients[key] = c
		return c
	}
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			method, path, ok := OperationPath(tc.Operation)
			if !ok {
				t.Fatalf("unknown operation %s", tc.Operation)
			}
			for k, v := range tc.Args["path"] {
				path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(fmt.Sprint(v)))
			}
			q := url.Values{}
			for k, v := range tc.Args["query"] {
				q.Set(k, fmt.Sprint(v))
			}
			var out map[string]any
			err := clientFor(tc.As, tc.Tenant).Do(ctx, method, path, q, tc.Args["body"], &out)
			if tc.Expect.OK {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				for _, k := range tc.Expect.Has {
					if _, ok := out[k]; !ok {
						t.Fatalf("response lacks %q: %v", k, out)
					}
				}
				return
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != tc.Expect.Error || (tc.Expect.Status != 0 && apiErr.Status != tc.Expect.Status) {
				t.Fatalf("got %v, want %d %s", err, tc.Expect.Status, tc.Expect.Error)
			}
		})
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // 测试夹具路径
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}
