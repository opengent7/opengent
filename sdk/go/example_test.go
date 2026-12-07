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

func ExampleClient_Login() {
	ctx := context.Background()
	c, err := opengent.New(opengent.Options{
		BaseURL: "https://opengent.example.com",
		Tenant:  "acme",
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
	c.SetTenant("another-tenant")
}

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
		case "instance.warning":
			fmt.Println(e.Type, e.Data["instance_id"], e.Data["code"])
		case "instance.updated", "operation.updated":
			fmt.Println(e.Type, e.Data["id"])
		}
	}
}
