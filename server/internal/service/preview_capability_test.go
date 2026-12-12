package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestMeServicePortPreviewsEnabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetUser ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "usr_1"
						*dest[1].(*string) = "alice@example.com"
						*dest[2].(*string) = "Alice"
						*dest[4].(*string) = "active"
						return nil
					}}
				}
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				if strings.Contains(query, "-- name: ListMembershipsForUser ") {
					return emptyRows{}, nil
				}
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			},
		})
		svc := NewMeService(bothScopeMockStore{q: q}, nil).SetPortPreviewsEnabled(enabled)
		me, err := svc.Get(context.Background(), auth.Identity{UserID: "usr_1"})
		if err != nil {
			t.Fatalf("Get(enabled=%v) err = %v", enabled, err)
		}
		if me.PortPreviewsEnabled != enabled {
			t.Fatalf("PortPreviewsEnabled = %v, want %v", me.PortPreviewsEnabled, enabled)
		}
	}
}

func TestOpenIDEAndOpenPreviewDisabledReturnReason(t *testing.T) {
	svc := &InstanceService{conn: ConnectOptions{PreviewDomain: ""}}

	if _, err := svc.OpenIDE(context.Background(), "ins_1"); err == nil {
		t.Fatal("OpenIDE() expected error when preview domain is empty")
	} else {
		e := errs.From(err)
		if e.Code != errs.CodeUnavailable || e.Details["reason"] != "previews_disabled" {
			t.Fatalf("OpenIDE() err = %v (code=%q details=%v), want UNAVAILABLE reason=previews_disabled", err, e.Code, e.Details)
		}
	}

	if _, err := svc.OpenPreview(context.Background(), "ins_1", 3000); err == nil {
		t.Fatal("OpenPreview() expected error when preview domain is empty")
	} else {
		e := errs.From(err)
		if e.Code != errs.CodeUnavailable || e.Details["reason"] != "previews_disabled" {
			t.Fatalf("OpenPreview() err = %v (code=%q details=%v), want UNAVAILABLE reason=previews_disabled", err, e.Code, e.Details)
		}
	}
}
