package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestActHibernateSetsDesiredStateHibernated(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var (
		desiredUpdates []string
		stateUpdates   []string
		opTypes        []string
	)
	q := sqlc.New(mockExecQueryDB{
		exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: SetInstanceDesiredState ") {
				desiredUpdates = append(desiredUpdates, args[0].(string))
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
			return pgconn.CommandTag{}, nil
		},
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockInstance "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ins_1"
					*dest[1].(*string) = "tnt_1"
					*dest[2].(*string) = "prj_1"
					*dest[3].(*string) = "usr_owner"
					*dest[5].(*string) = string(domain.StateRunning)
					*dest[6].(*string) = "running"
					return nil
				}}
			case strings.Contains(query, "-- name: GetProjectMemberRole "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
			case strings.Contains(query, "-- name: CreateOperation "):
				opTypes = append(opTypes, args[4].(string))
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = args[0].(string)
					*dest[1].(*string) = args[1].(string)
					*dest[2].(*string) = args[2].(string)
					*dest[3].(*string) = args[3].(string)
					*dest[4].(*string) = args[4].(string)
					*dest[5].(*string) = args[5].(string)
					return nil
				}}
			case strings.Contains(query, "-- name: UpdateInstanceState "):
				stateUpdates = append(stateUpdates, args[0].(string))
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ins_1"
					*dest[1].(*string) = "tnt_1"
					*dest[2].(*string) = "prj_1"
					*dest[3].(*string) = "usr_owner"
					*dest[5].(*string) = args[0].(string)
					if len(desiredUpdates) > 0 {
						*dest[6].(*string) = desiredUpdates[len(desiredUpdates)-1]
					}
					return nil
				}}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
	})
	svc := &InstanceService{store: txMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), clock: fixedClock(now)}
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})

	_, err := svc.Act(ctx, "ins_1", domain.ActionHibernate, ActionOptions{})
	if !errors.Is(err, lifecycle.ErrQueueNotStarted) {
		t.Fatalf("Act(hibernate) err = %v, want ErrQueueNotStarted after DB transitions", err)
	}
	if len(desiredUpdates) != 1 || desiredUpdates[0] != string(domain.StateHibernated) {
		t.Fatalf("desiredUpdates = %v, want [%s]", desiredUpdates, domain.StateHibernated)
	}
	if len(opTypes) != 1 || opTypes[0] != lifecycle.OpHibernate {
		t.Fatalf("opTypes = %v, want [%s]", opTypes, lifecycle.OpHibernate)
	}
	if len(stateUpdates) != 1 || stateUpdates[0] != string(domain.StateHibernating) {
		t.Fatalf("stateUpdates = %v, want [%s]", stateUpdates, domain.StateHibernating)
	}
}
