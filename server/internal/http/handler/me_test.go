package handler

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

type fakeMeService struct {
	me *service.Me
}

func (f *fakeMeService) Get(context.Context, auth.Identity) (*service.Me, error) {
	return f.me, nil
}

func (f *fakeMeService) Update(context.Context, auth.Identity, service.MeUpdate) (*service.Me, error) {
	return f.me, nil
}

func TestGetMeEmitsPortPreviewsEnabled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "enabled true", enabled: true},
		{name: "enabled false", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &API{
				Me: &fakeMeService{
					me: &service.Me{
						User: service.MeUser{
							ID:    "usr_1",
							Email: "alice@example.com",
							Name:  "Alice",
						},
						Tenants:             []service.TenantMembership{},
						PortPreviewsEnabled: tc.enabled,
					},
				},
			}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"})
			resp, err := api.GetMe(ctx, gen.GetMeRequestObject{})
			if err != nil {
				t.Fatalf("GetMe() err = %v", err)
			}
			body := resp.(gen.GetMe200JSONResponse)
			if body.PortPreviewsEnabled == nil || *body.PortPreviewsEnabled != tc.enabled {
				t.Fatalf("PortPreviewsEnabled = %v, want %v", body.PortPreviewsEnabled, tc.enabled)
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal GetMe response: %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal GetMe response: %v", err)
			}
			v, ok := decoded["port_previews_enabled"]
			if !ok {
				t.Fatalf("JSON %s omitted port_previews_enabled", raw)
			}
			if got, ok := v.(bool); !ok || got != tc.enabled {
				t.Fatalf("JSON port_previews_enabled = %#v, want %v", v, tc.enabled)
			}

			name := "Alice Updated"
			updResp, err := api.UpdateMe(ctx, gen.UpdateMeRequestObject{Body: &gen.UpdateMeRequest{Name: &name}})
			if err != nil {
				t.Fatalf("UpdateMe() err = %v", err)
			}
			updBody := updResp.(gen.UpdateMe200JSONResponse)
			if updBody.PortPreviewsEnabled == nil || *updBody.PortPreviewsEnabled != tc.enabled {
				t.Fatalf("UpdateMe PortPreviewsEnabled = %v, want %v", updBody.PortPreviewsEnabled, tc.enabled)
			}
		})
	}
}
