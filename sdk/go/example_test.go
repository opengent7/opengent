package opengent_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	opengent "github.com/opengent7/opengent/sdk/go"
	"github.com/opengent7/opengent/sdk/go/gen"
)

// 这些示例需要运行中的平台，只编译不执行（没有 Output 注释）；它们与 README 中的用法保持一致。

// 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY（服务账号 Key 或个人 API Token）与 OPENGENT_TENANT。
func ExampleNew() {
	c, err := opengent.New(opengent.Options{})
	if err != nil {
		log.Fatal(err)
	}
	projects, err := c.Projects.List(context.Background(), &gen.ListProjectsParams{})
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range projects.Items {
		fmt.Println(p.Id, p.Name)
	}
}

// 用户登录：401 时自动刷新一次令牌，OnTokens 用于持久化新令牌。
func ExampleClient_Login() {
	ctx := context.Background()
	c, err := opengent.New(opengent.Options{
		BaseURL: "https://opengent.example.com",
		Tenant:  "acme",
		// 保存刷新令牌，下次以 Options.RefreshToken 启动；回调可能并发执行。
		OnTokens: func(t opengent.Tokens) {
			if err := os.WriteFile("refresh-token", []byte(t.RefreshToken), 0o600); err != nil {
				log.Print(err)
			}
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.Login(ctx, "dev@example.com", "password"); err != nil {
		log.Fatal(err)
	}
	c.SetTenant("another-tenant") // 之后的请求使用另一个租户
}

// 生命周期操作返回 202 与 Operation；WaitForOperation 轮询到操作结束。
func ExampleClient_WaitForOperation() {
	ctx := context.Background()
	c, err := opengent.New(opengent.Options{})
	if err != nil {
		log.Fatal(err)
	}
	out, err := c.Instances.Create(ctx, gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_01hx…"})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.WaitForOperation(ctx, out.Operation.Id, opengent.WaitOptions{}); err != nil {
		var opErr *opengent.OperationError
		if errors.As(err, &opErr) {
			log.Fatalf("operation %s failed: %s", opErr.OperationID, opErr.Code)
		}
		log.Fatal(err)
	}
	fmt.Println("instance ready:", out.Instance.Id)
}

// Paginate 把游标分页的列表接口变成迭代器。
func ExamplePaginate() {
	ctx := context.Background()
	c, err := opengent.New(opengent.Options{})
	if err != nil {
		log.Fatal(err)
	}
	instances := opengent.Paginate(ctx, func(ctx context.Context, token *string) ([]gen.Instance, *string, error) {
		page, err := c.Instances.List(ctx, &gen.ListInstancesParams{PageToken: token})
		if err != nil {
			return nil, nil, err
		}
		return page.Items, page.NextPageToken, nil
	})
	for inst, err := range instances {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(inst.Id, inst.Name, inst.State)
	}
}

// 按错误码判断，不解析 Message；RequestID 用于关联服务端日志。
func ExampleAPIError() {
	ctx := context.Background()
	c, err := opengent.New(opengent.Options{})
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.Instances.Create(ctx, gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_01hx…"})
	var apiErr *opengent.APIError
	if errors.As(err, &apiErr) && apiErr.Code == opengent.CodeQuotaExceeded {
		fmt.Println("quota exceeded, limit:", apiErr.Details["limit"], "request:", apiErr.RequestID)
	}
}

// 事件流断线后自动重连并续传；收到 resync 时重新拉取实例列表（展示告警时同步分页重载事件历史，遇 403/404 清空缓存告警）。
func ExampleClient_StreamEvents() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := opengent.New(opengent.Options{})
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range c.StreamEvents(ctx, opengent.StreamOptions{Scope: "mine"}) {
		if err != nil {
			log.Fatal(err)
		}
		switch e.Type {
		case "resync":
			// 重新拉取实例列表；若展示实例告警则分页重载 GET /instances/{instance}/events，遇 403/404 清空缓存告警
		case "instance.warning":
			fmt.Println(e.Type, e.Data["instance_id"], e.Data["code"])
		case "instance.updated", "operation.updated":
			fmt.Println(e.Type, e.Data["id"])
		}
	}
}
