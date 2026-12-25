package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var _ sandbox.TemplateRegistry = (*TargetService)(nil)

func templateCredentialChanged(cfg sqlc.TargetSandboxConfig, registered int64) bool {
	return registered < cfg.CredentialRevision || registered > cfg.ConfigurationRevision
}

func (s *TargetService) lockTemplateRegistration(ctx context.Context, q *sqlc.Queries, t sandbox.Target, tpl sandbox.Template) (sandbox.TemplateRegistration, error) {
	cfg, err := lockCurrentTemplateConfiguration(ctx, q, t)
	if err != nil {
		return sandbox.TemplateRegistration{}, err
	}
	stale := cfg.ConfigurationRevision != t.ConfigurationRevision
	binding := t.Driver == "vercel" && tpl.Status == "building" && tpl.ResourceID != "" &&
		tpl.ResourceID == tpl.ResourceAccount && tpl.BuildID != "" && tpl.Prior != nil && !tpl.Republishing
	if cfg.Driver != t.Driver || stale && (!binding || templateCredentialChanged(cfg, t.ConfigurationRevision)) {
		return sandbox.TemplateRegistration{}, errs.New(errs.CodeConflict, "sandbox configuration changed during template operation")
	}
	scope := s.templateScope(t, tpl.Name, tpl.Image)
	if (tpl.ResourceID != "" || tpl.ResourceAccount != "") && (len(scope) == 0 || !bytes.Equal(scope, s.templateScope(sandboxConfigTarget(cfg, ""), tpl.Name, tpl.Image))) {
		return sandbox.TemplateRegistration{}, sandbox.ErrTemplateIdentity
	}
	row, err := q.LockSandboxTemplate(ctx, sqlc.LockSandboxTemplateParams{
		TenantID: t.TenantID, TargetID: t.ID, Name: tpl.Name,
		Vercel: t.Driver == "vercel", PublicationSeconds: int32(sandbox.TemplatePublicationTimeout / time.Second),
	})
	if errors.Is(err, pgx.ErrNoRows) && !stale {
		return sandbox.TemplateRegistration{}, nil
	}
	if err != nil {
		return sandbox.TemplateRegistration{}, err
	}
	if stale && (row.Status != "building" || row.BuildID != tpl.BuildID || row.ResourceAccount != tpl.ResourceAccount ||
		row.RegisteredRevision != t.ConfigurationRevision || row.ResourceID != "" && row.ResourceID != tpl.ResourceID) {
		return sandbox.TemplateRegistration{}, sandbox.ErrTemplateIdentity
	}
	registration := sandbox.TemplateRegistration{
		Version: row.TemplateVersion, Bound: row.ResourceID != "", Publishing: row.Publishing,
		CredentialChanged: templateCredentialChanged(cfg, row.RegisteredRevision),
	}
	if strings.HasPrefix(row.Error, "cleanup:") {
		return sandbox.TemplateRegistration{}, sandbox.ErrTemplateIdentity
	}
	if !bytes.Equal(scope, row.ResourceScope) || row.Image != tpl.Image || int64(row.CpuCount) != tpl.CPUCount ||
		int64(row.MemoryMb) != tpl.MemoryMB {
		if stale || registration.Bound && (tpl.Prior != nil || tpl.Status != "failed" || tpl.ResourceID != "") {
			return sandbox.TemplateRegistration{}, sandbox.ErrTemplateIdentity
		}
		return registration, nil
	}
	if registration.Bound && tpl.ResourceAccount != "" && row.ResourceAccount != tpl.ResourceAccount {
		return sandbox.TemplateRegistration{}, sandbox.ErrTemplateIdentity
	}
	if t.Driver == "vercel" && !registration.Bound && row.ResourceAccount != "" && row.Status != "ready" && registration.CredentialChanged {
		return sandbox.TemplateRegistration{}, sandbox.ErrTemplateIdentity
	}
	if !registration.CredentialChanged || (registration.Bound && tpl.ResourceAccount != "") {
		registration.ResourceID, registration.BuildID, registration.Status = row.ResourceID, row.BuildID, row.Status
		registration.ResourceAccount = row.ResourceAccount
	} else if row.Status == "ready" {
		registration.ResourceID, registration.BuildID = row.ResourceID, row.BuildID
		registration.Status = row.Status
	}
	return registration, nil
}

func (s *TargetService) LookupSandboxTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) (sandbox.TemplateRegistration, error) {
	var prior sandbox.TemplateRegistration
	err := s.store.WithScope(ctx, store.Scope{TenantID: t.TenantID}, func(q *sqlc.Queries) error {
		var err error
		prior, err = s.lockTemplateRegistration(ctx, q, t, tpl)
		return err
	})
	return prior, err
}

func (s *TargetService) ClaimSandboxTemplateBuild(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	if tpl.ResourceID == "" || tpl.BuildID == "" {
		return sandbox.ErrTemplateIdentity
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: t.TenantID}, func(q *sqlc.Queries) error {
		current, err := s.lockTemplateRegistration(ctx, q, t, tpl)
		if err != nil {
			return err
		}
		if current.ResourceID != tpl.ResourceID || current.BuildID != tpl.BuildID || current.Status != "building" {
			return sandbox.ErrTemplateIdentity
		}
		n, err := q.ClaimSandboxTemplateBuild(ctx, sqlc.ClaimSandboxTemplateBuildParams{
			TenantID: t.TenantID, TargetID: t.ID, Name: tpl.Name, ResourceID: tpl.ResourceID, BuildID: tpl.BuildID,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("template build start already claimed, retry after the active request")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: t.TenantID, Action: "startSandboxTemplateBuild", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{"driver": t.Driver, "revision": t.ConfigurationRevision, "status": current.Status},
		})
	})
}

func allowTemplateRegistration(current sandbox.TemplateRegistration, tpl sandbox.Template) (bool, error) {
	if current.Publishing && (current.BuildID == "" || tpl.BuildID != current.BuildID) {
		return false, sandbox.ErrTemplateIdentity
	}
	if !current.Bound {
		if tpl.Prior != nil && !tpl.Prior.Bound && tpl.ResourceID == "" && tpl.Status == "ready" && current.Status == "ready" &&
			(tpl.Prior.Status == "ready" || tpl.Prior.Version == "" || current.BuildID == tpl.BuildID) {
			return false, nil
		}
		if tpl.Prior == nil {
			return true, nil
		}
		if tpl.Prior.Bound || (tpl.ResourceID != "" && tpl.Status != "building") {
			return false, sandbox.ErrTemplateIdentity
		}
		if tpl.Prior.Version == current.Version {
			return true, nil
		}
		if tpl.BuildID == "" || tpl.BuildID != current.BuildID {
			return false, sandbox.ErrTemplateIdentity
		}
		if tpl.ResourceID == "" && current.Status == tpl.Status {
			return false, nil
		}
		if current.Status != "building" {
			return false, sandbox.ErrTemplateIdentity
		}
		return true, nil
	}
	if tpl.ResourceID == "" {
		if prior := tpl.Prior; prior != nil && (!prior.Bound || prior.Version != current.Version ||
			tpl.Status != "ready" || current.Status != "ready") {
			return false, sandbox.ErrTemplateIdentity
		}
		return false, nil
	}
	if current.ResourceID == "" || (current.CredentialChanged && current.ResourceAccount == "") ||
		(current.ResourceAccount != "" && current.ResourceAccount != tpl.ResourceAccount) {
		return false, sandbox.ErrTemplateIdentity
	}
	sameBuild := current.ResourceID == tpl.ResourceID && current.BuildID == tpl.BuildID
	if tpl.Status == "building" && tpl.Prior != nil && tpl.Prior.Version == current.Version && (!sameBuild || tpl.BuildID == "") {
		return true, nil
	}
	if sameBuild {
		if tpl.Prior != nil && current.Status == tpl.Status && current.Publishing == tpl.Republishing {
			return false, nil
		}
		if current.Status != "building" && current.Status != tpl.Status {
			return false, sandbox.ErrTemplateIdentity
		}
		return true, nil
	}
	return false, sandbox.ErrTemplateIdentity
}

func (s *TargetService) RecordSandboxTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: t.TenantID}, func(q *sqlc.Queries) error {
		current, err := s.lockTemplateRegistration(ctx, q, t, tpl)
		if err != nil {
			return err
		}
		if t.Driver == "vercel" && tpl.ResourceID == "" {
			if current.Bound && tpl.Prior == nil {
				return sandbox.ErrTemplateIdentity
			}
			// external: VCR HEAD cannot prove who uploaded a custom manifest.
			if !current.Bound && current.ResourceAccount != "" && (current.Status == "building" || current.Status == "failed") &&
				tpl.Status != "building" && current.BuildID != tpl.BuildID {
				return sandbox.ErrTemplateIdentity
			}
		}
		if (t.Driver == "space" || t.Driver == "e2b" || t.Driver == "cubesandbox") &&
			current.Bound && tpl.ResourceID != "" && (current.ResourceID != tpl.ResourceID || current.BuildID != tpl.BuildID) {
			if tpl.Prior == nil || !tpl.Prior.Bound || current.CredentialChanged || tpl.BuildID == "" ||
				tpl.Prior.ResourceID != current.ResourceID || tpl.Prior.BuildID != current.BuildID {
				return sandbox.ErrTemplateIdentity
			}
			if current.ResourceID == tpl.ResourceID {
				if current.Status != "failed" || current.BuildID == "" {
					return sandbox.ErrTemplateIdentity
				}
			} else if tpl.ConfirmedAbsentID != current.ResourceID || (current.Status != "failed" && current.Status != "ready") {
				return sandbox.ErrTemplateIdentity
			}
		}
		if write, err := allowTemplateRegistration(current, tpl); err != nil || !write {
			return err
		}
		var republishSeconds int32
		if tpl.Republishing {
			if t.Driver != "vercel" || !current.Bound || current.ResourceID != tpl.ResourceID || tpl.Status != "building" || tpl.BuildID == "" {
				return sandbox.ErrTemplateIdentity
			}
			republishSeconds = int32(sandbox.TemplatePublicationTimeout / time.Second)
		}
		if err := q.UpsertSandboxTemplate(ctx, sqlc.UpsertSandboxTemplateParams{
			Vercel:             t.Driver == "vercel",
			RepublishSeconds:   republishSeconds,
			ResourceAccount:    tpl.ResourceAccount,
			ResourceID:         tpl.ResourceID,
			ResourceScope:      s.templateScope(t, tpl.Name, tpl.Image),
			RegisteredRevision: t.ConfigurationRevision,
			BuildID:            tpl.BuildID,
			TargetID:           t.ID, TenantID: t.TenantID, Name: tpl.Name, Image: tpl.Image, CpuCount: int32(min(tpl.CPUCount, 1<<20)), //nolint:gosec // 已截断
			MemoryMb: int32(min(tpl.MemoryMB, 1<<30)), Status: tpl.Status, Error: truncate(sandbox.Redact(tpl.Error, t.APIKey), 2000), //nolint:gosec // 已截断
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: t.TenantID, Action: "registerSandboxTemplate", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{"driver": t.Driver, "revision": t.ConfigurationRevision, "status": tpl.Status},
		})
	})
}
