package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const imageVerificationActor = "image-verification"

func scanResultFromProto(m *tunnelv1.ImageScanResult) domain.ScanResult {
	if m == nil {
		return domain.ScanResult{Error: "the build machine did not report a scan result"}
	}
	r := domain.ScanResult{OK: m.GetOk(), Error: truncate(m.GetError(), 200), JavaDB: m.GetJavaDb(), Total: int(m.GetTotal()), Truncated: m.GetTruncated()}
	if t, err := time.Parse(time.RFC3339, m.GetDbUpdatedAt()); err == nil {
		r.DBUpdatedAt = t
	}
	for i, v := range m.GetVulnerabilities() {
		if i >= 3000 {
			r.Truncated = true
			break
		}
		r.Vulns = append(r.Vulns, domain.Vulnerability{
			ID: truncate(v.GetId(), 64), Pkg: truncate(v.GetPkg(), 256), Installed: truncate(v.GetInstalled(), 128),
			Fixed: truncate(v.GetFixed(), 256), Severity: domain.NormalizeSeverity(v.GetSeverity()), Status: truncate(v.GetStatus(), 32),
			Base: v.GetBase(), Target: truncate(v.GetTarget(), 256), Type: truncate(v.GetType(), 32), Title: truncate(v.GetTitle(), 200),
		})
	}
	if r.Total < len(r.Vulns) {
		r.Total = len(r.Vulns)
	}
	return r
}

func tenantScanPolicy(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.ScanPolicy, error) {
	settings, err := imageBuildSettings(ctx, q)
	if err != nil {
		return domain.ScanPolicy{}, err
	}
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return domain.ScanPolicy{}, err
	}
	p, err := domain.ParseImagePolicy(t.ImagePolicy)
	if err != nil {
		return domain.ScanPolicy{}, err
	}
	return domain.EffectiveScanPolicy(settings, p), nil
}

func gateBuiltImage(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild, scan domain.ScanResult,
	stripped []string, now time.Time,
) error {
	policy, err := tenantScanPolicy(ctx, q, b.TenantID)
	if err != nil {
		return err
	}
	if b.Trigger == domain.BuildTriggerRescan && b.SourceBuildID.Valid {
		if src, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: b.TenantID, ID: b.SourceBuildID.String}); err == nil {
			_ = json.Unmarshal(src.StrippedFiles, &stripped)
		}
	}
	if stripped == nil {
		stripped = []string{}
	}
	if len(stripped) > 200 {
		stripped = stripped[:200]
	}
	status, blocking := domain.EvaluateScan(scan, policy)
	summary, err := json.Marshal(domain.ScanSummary(scan, policy, now))
	if err != nil {
		return err
	}
	vulns := scan.Vulns
	if vulns == nil {
		vulns = []domain.Vulnerability{}
	}
	findings, err := json.Marshal(vulns)
	if err != nil {
		return err
	}
	strippedRaw, err := json.Marshal(stripped)
	if err != nil {
		return err
	}
	dbVersion := ""
	if !scan.DBUpdatedAt.IsZero() {
		dbVersion = scan.DBUpdatedAt.UTC().Format(time.RFC3339)
	}
	b, err = q.SetImageBuildScan(ctx, sqlc.SetImageBuildScanParams{
		ScanStatus: status, ScanSummary: summary, ScanFindings: findings, ScanDbVersion: dbVersion,
		ScannedAt: ts(now), StrippedFiles: strippedRaw, TenantID: b.TenantID, ID: b.ID,
	})
	if err != nil {
		return err
	}
	if err := rec.Record(ctx, q, audit.Entry{
		TenantID: b.TenantID, ActorType: audit.ActorSystem, ActorID: "image-build", Action: "scanCustomImageBuild",
		ResourceType: "custom_image_build", ResourceID: b.ID,
		Params: map[string]any{"scan_status": status, "blocking": blocking, "total": scan.Total, "db_version": dbVersion, "policy": policy},
	}); err != nil {
		return err
	}
	if b.Trigger != domain.BuildTriggerRescan {
		if err := CheckImageStorageQuota(ctx, q, b.TenantID, 0); err != nil {
			if errs.From(err).Code != errs.CodeQuotaExceeded {
				return err
			}
			return setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrQuotaExceeded, "the image storage quota is exceeded", domain.VerificationSkipped, "")
		}
	}
	switch status {
	case domain.ScanFailed:
		return setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrScanFailed, "the vulnerability scan failed; rescan the build", domain.VerificationSkipped, "")
	case domain.ScanBlocked:
		return setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrScanBlocked,
			fmt.Sprintf("%d vulnerabilities in the added layers are blocked by the scan policy", blocking), domain.VerificationPending, "")
	}
	return continueAfterScan(ctx, q, rec, b)
}

func continueAfterScan(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild) error {
	policy, switches, err := tenantImageSwitches(ctx, q, b.TenantID)
	if err != nil {
		return err
	}
	if !domain.VerificationRequired(switches.VerificationMode, b.Trigger, false) {
		return setBuildOutcome(ctx, q, rec, b, domain.BuildSucceeded, "", "", domain.VerificationSkipped, "")
	}
	if switches.VerificationMode == domain.VerificationModeFirstBuild {
		proof, err := q.GetRevisionVerification(ctx, sqlc.GetRevisionVerificationParams{
			TenantID: b.TenantID, CustomImageID: b.CustomImageID, Revision: b.Revision, RuntimeVersionID: b.RuntimeVersionID,
		})
		if err == nil {
			return setBuildOutcome(ctx, q, rec, b, domain.BuildSucceeded, "", "", domain.VerificationSkipped, proof.String)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: b.TenantID, ID: b.CustomImageID})
	if err != nil {
		return err
	}
	var configured CustomImageVerification
	if len(img.Verification) > 0 {
		if err := json.Unmarshal(img.Verification, &configured); err != nil {
			return err
		}
	}
	buildCreator := b.CreatedBy.String
	if configured.OwnerID == "" && img.ProjectID.String != "" {
		owner, err := resolveProjectVerificationOwner(ctx, q, b.TenantID, img.ProjectID.String, buildCreator)
		if err != nil {
			return err
		}
		if owner != "" {
			buildCreator = owner
		}
	}
	verifier, ok := domain.ResolveImageVerifier(domain.ImageVerifier{
		ProjectID: configured.ProjectID, OwnerID: configured.OwnerID, InstanceClass: configured.InstanceClass,
	}, img.ProjectID.String, buildCreator)
	if !ok {
		if policy.RequireTenantImageVerification {
			return setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrVerificationNotConfigured,
				"online verification is required but the image has no verification project; set one in the image settings and build again",
				domain.VerificationSkipped, "")
		}
		return setBuildOutcome(ctx, q, rec, b, domain.BuildSucceeded, "", "", domain.VerificationSkipped, "")
	}
	settings := VerificationSettings{TenantID: b.TenantID, ProjectID: verifier.ProjectID, OwnerID: verifier.OwnerID, InstanceClass: verifier.InstanceClass}
	report, err := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}, Settings: &settings})
	if err != nil {
		return err
	}
	createdBy := b.CreatedBy.String
	if createdBy == "" {
		createdBy = imageVerificationActor
	}
	runtimeVersion, err := q.GetRuntimeVersionByID(ctx, b.RuntimeVersionID)
	if err != nil {
		return err
	}
	v, err := q.CreateImageVerification(ctx, sqlc.CreateImageVerificationParams{
		ID: ids.New(ids.RuntimeVerification), RuntimeVersionID: b.RuntimeVersionID, TenantID: b.TenantID, Report: report,
		CreatedBy: createdBy, CustomImageBuildID: text(b.ID), MetadataRevision: runtimeVersion.MetadataRevision,
	})
	if err != nil {
		return err
	}
	return setBuildOutcome(ctx, q, rec, b, domain.BuildVerifying, "", "", domain.VerificationRunning, v.ID)
}

func resolveProjectVerificationOwner(ctx context.Context, q *sqlc.Queries, tenantID, projectID, creator string) (string, error) {
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return creator, nil
	}
	if err != nil {
		return "", err
	}
	if creator != "" {
		err := checkInstanceOwner(ctx, q, project, creator)
		if err == nil {
			return creator, nil
		}
		var ae *errs.Error
		if !errors.As(err, &ae) || ae.Code != errs.CodeInvalidArgument {
			return "", err
		}
	}
	fallback, err := q.FindFallbackVerificationOwner(ctx, sqlc.FindFallbackVerificationOwnerParams{
		TenantID: tenantID, ProjectID: projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return creator, nil
	}
	if err != nil {
		return "", err
	}
	return fallback, nil
}

func setBuildOutcome(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild, status, code, msg, verification, verificationID string) error {
	arg := sqlc.SetImageBuildOutcomeParams{
		Status: status, ErrorCode: code, Error: msg, VerificationStatus: verification, TenantID: b.TenantID, ID: b.ID,
	}
	if verificationID != "" {
		arg.VerificationID = text(verificationID)
	} else {
		arg.VerificationID = b.VerificationID
	}
	arg.VerificationExempt = status == domain.BuildSucceeded && verification == domain.VerificationSkipped && !arg.VerificationID.Valid
	out, err := q.SetImageBuildOutcome(ctx, arg)
	if err != nil {
		return err
	}
	params := map[string]any{"status": out.Status, "scan_status": out.ScanStatus, "verification_status": out.VerificationStatus}
	if code != "" {
		params["error_code"] = code
	}
	if verificationID != "" {
		params["verification_id"] = verificationID
	}
	return rec.Record(ctx, q, audit.Entry{
		TenantID: b.TenantID, ActorType: audit.ActorSystem, ActorID: "image-build", Action: "gateCustomImageBuild",
		ResourceType: "custom_image_build", ResourceID: b.ID, Params: params,
	})
}

func finishImageVerification(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, v sqlc.RuntimeVerification, failure string) (string, error) {
	b, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: v.TenantID, ID: v.CustomImageBuildID.String})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (b.Status != domain.BuildVerifying || b.VerificationID.String != v.ID)) {
		return "image verification no longer belongs to this build", nil
	}
	if err != nil {
		return "", err
	}
	if failure == "" && b.RuntimeVersionID != v.RuntimeVersionID {
		failure = "verification instance runtime version changed"
	}
	if failure == "" {
		failure, err = verificationRuntimeFailure(ctx, q, v)
		if err != nil {
			return "", err
		}
	}
	if failure != "" {
		return failure, setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrVerificationFailed, failure, domain.VerificationFailed, v.ID)
	}
	return "", setBuildOutcome(ctx, q, rec, b, domain.BuildSucceeded, "", "", domain.VerificationPassed, v.ID)
}

func (s *CustomImageService) WaiveScan(ctx context.Context, buildID, reason string) (CustomImageBuildView, error) {
	if reason == "" || utf8.RuneCountInString(reason) > 500 {
		return CustomImageBuildView{}, invalidArgument("reason", errors.New("must be 1-500 characters"))
	}
	var out CustomImageBuildView
	now := s.now()
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		b, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		if err := authz.CanTenant(a.p, authz.CustomImageApprove); err != nil {
			return err
		}
		if b, err = q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: a.tenantID, ID: b.ID}); err != nil {
			return err
		}
		policy, err := tenantScanPolicy(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		switch err := domain.CheckScanWaiver(b.Status, b.ScanStatus, b.ErrorCode, policy); {
		case errors.Is(err, domain.ErrScanWaiverDisabled):
			return errs.New(errs.CodePermissionDenied, "scan waivers are disabled by the tenant or platform policy").
				WithDetails(map[string]any{"reason": "waiver_disabled"})
		case err != nil:
			return errs.New(errs.CodeInvalidState, "only builds blocked by the scan policy can be waived").
				WithDetails(map[string]any{"status": b.Status, "scan_status": b.ScanStatus})
		}
		waiver, err := json.Marshal(map[string]any{"by": a.p.UserID, "reason": reason, "at": now.UTC().Format(time.RFC3339)})
		if err != nil {
			return err
		}
		if b, err = q.WaiveImageBuildScan(ctx, sqlc.WaiveImageBuildScanParams{Waiver: waiver, TenantID: a.tenantID, ID: b.ID}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "waiveCustomImageBuildScan", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID, "revision": b.Revision, "reason": reason},
		}); err != nil {
			return err
		}
		if err := continueAfterScan(ctx, q, s.audit, b); err != nil {
			return err
		}
		b, err = q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: a.tenantID, ID: b.ID})
		if err != nil {
			return err
		}
		out, err = imageBuildView(b)
		return err
	})
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("waive scan of %s: %w", buildID, err)
	}
	if out.Status == domain.BuildSucceeded && s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx)
	}
	return out, nil
}

func (s *CustomImageService) Rescan(ctx context.Context, buildID string) (CustomImageBuildView, error) {
	var out CustomImageBuildView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		src, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		if !s.buildEnabled {
			return errs.New(errs.CodeBuildServiceUnavailable, "the image build service is not enabled")
		}
		if _, err := q.LockVerificationRuntime(ctx, src.RuntimeVersionID); err != nil {
			return err
		}
		src, err = q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: a.tenantID, ID: src.ID})
		if err != nil {
			return notFoundOr(err, "custom image build")
		}
		if !domain.RescanSourceAllowed(src.Status, src.ScanStatus, src.ImageRef) {
			return errs.New(errs.CodeInvalidState, "the build has no pushed image to rescan").
				WithDetails(map[string]any{"status": src.Status, "scan_status": src.ScanStatus})
		}
		rev, err := getImageRevision(ctx, q, a.tenantID, src.CustomImageID, src.Revision, false)
		if err != nil {
			return err
		}
		if !domain.RevisionBuildable(rev.ApprovalStatus) {
			return errs.New(errs.CodeInvalidState, "a rejected revision cannot be rescanned").WithDetails(map[string]any{"revision": rev.Revision})
		}
		if err := checkBuildBeforeApproval(ctx, q, a.tenantID, rev); err != nil {
			return err
		}
		if latest, lerr := q.GetLatestImageBuildFor(ctx, sqlc.GetLatestImageBuildForParams{
			TenantID: a.tenantID, CustomImageID: src.CustomImageID, Revision: src.Revision, RuntimeVersionID: src.RuntimeVersionID, Platform: src.Platform,
		}); lerr == nil && domain.BuildInProgress(latest.Status) {
			return errs.New(errs.CodeConflict, "a build of this revision and runtime is already in progress").
				WithDetails(map[string]any{"build_id": latest.ID, "revision": src.Revision, "runtime_version_id": src.RuntimeVersionID})
		} else if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		b, err := q.CreateCustomImageBuild(ctx, sqlc.CreateCustomImageBuildParams{
			ID: ids.New(ids.CustomImageBuild), TenantID: a.tenantID, ProjectID: src.ProjectID, CustomImageID: src.CustomImageID,
			Revision: src.Revision, RuntimeVersionID: src.RuntimeVersionID, BaseImageRef: src.BaseImageRef, Platform: src.Platform,
			Trigger: domain.BuildTriggerRescan, CreatedBy: text(a.p.UserID), SourceBuildID: text(src.ID), ImageRef: src.ImageRef,
			ImageRepository: src.ImageRepository,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a build of this revision and runtime is already in progress").
				WithDetails(map[string]any{"revision": src.Revision, "runtime_version_id": src.RuntimeVersionID})
		}
		if err != nil {
			return err
		}
		if out, err = imageBuildView(b); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "rescanCustomImageBuild", ResourceType: "custom_image_build", ResourceID: src.ID,
			Params: map[string]any{"custom_image_id": src.CustomImageID, "build_id": b.ID, "image_ref": src.ImageRef},
		})
	})
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("rescan build %s: %w", buildID, err)
	}
	if s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx)
	}
	return out, nil
}

func (s *CustomImageService) Publish(ctx context.Context, id string, revision int32, rollout string) (CustomImageView, error) {
	if revision <= 0 {
		return CustomImageView{}, invalidArgument("revision", errors.New("must be a revision number"))
	}
	if rollout != "" && !domain.ValidRevisionRollout(rollout) {
		return CustomImageView{}, invalidArgument("rollout", errors.New("must be on_next_start or when_idle"))
	}
	var out CustomImageView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if err := q.LockCustomImageForPublish(ctx, sqlc.LockCustomImageForPublishParams{TenantID: a.tenantID, ID: id}); err != nil {
			return err
		}
		img, err := s.loadImage(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		rev, err := getImageRevision(ctx, q, a.tenantID, id, revision, false)
		if err != nil {
			return err
		}
		if !domain.RevisionPublishable(rev.ApprovalStatus) {
			return errs.New(errs.CodeImageApprovalRequired, "the revision must be approved by a tenant admin").
				WithDetails(map[string]any{"revision": revision, "approval_status": rev.ApprovalStatus})
		}
		if rollout == "" {
			policy, _, err := tenantImageSwitches(ctx, q, a.tenantID)
			if err != nil {
				return err
			}
			rollout = policy.RevisionRollout
		}
		if err := q.LockImagePublishInstances(ctx, sqlc.LockImagePublishInstancesParams{TenantID: a.tenantID, CustomImageID: text(id)}); err != nil {
			return err
		}
		pending, err := q.MarkImageInstancesForRevision(ctx, sqlc.MarkImageInstancesForRevisionParams{
			TenantID: a.tenantID, CustomImageID: text(id), WhenIdle: rollout == domain.RevisionRolloutWhenIdle,
		})
		if err != nil {
			return err
		}
		if err := q.LockImageRevisionRuntimes(ctx, sqlc.LockImageRevisionRuntimesParams{
			TenantID: a.tenantID, CustomImageID: id, Revision: revision,
		}); err != nil {
			return err
		}
		if err := q.LockImageRevisionBuilds(ctx, sqlc.LockImageRevisionBuildsParams{
			TenantID: a.tenantID, CustomImageID: id, Revision: revision,
		}); err != nil {
			return err
		}
		build, err := q.GetPublishableBuild(ctx, sqlc.GetPublishableBuildParams{TenantID: a.tenantID, CustomImageID: id, Revision: revision})
		if errors.Is(err, pgx.ErrNoRows) {
			latest, lerr := q.GetLatestRevisionBuild(ctx, sqlc.GetLatestRevisionBuildParams{TenantID: a.tenantID, CustomImageID: id, Revision: revision})
			details := map[string]any{"revision": revision, "build_status": ""}
			switch {
			case errors.Is(lerr, pgx.ErrNoRows):
			case lerr != nil:
				return lerr
			case latest.Status == domain.BuildRejected && latest.ErrorCode == domain.BuildErrScanBlocked:
				return errs.New(errs.CodeImageScanBlocked, "the latest build is blocked by the vulnerability scan policy").
					WithDetails(map[string]any{"revision": revision, "build_id": latest.ID})
			default:
				details["build_status"], details["build_id"] = latest.Status, latest.ID
			}
			return errs.New(errs.CodeImageNotReady, "the revision has no successful build yet").WithDetails(details)
		}
		if err != nil {
			return err
		}
		prev := any(nil)
		if img.PublishedRevision.Valid {
			prev = img.PublishedRevision.Int32
		}
		img, err = q.PublishCustomImage(ctx, sqlc.PublishCustomImageParams{Revision: pgtype.Int4{Int32: revision, Valid: true}, TenantID: a.tenantID, ID: id})
		if err != nil {
			return err
		}
		if out, err = imageView(ctx, q, img); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "publishCustomImage", ResourceType: "custom_image", ResourceID: id,
			Params: map[string]any{
				"revision": revision, "previous_revision": prev, "build_id": build.ID, "image_ref": build.ImageRef,
				"instances_pending": pending, "rollout": rollout,
			},
		})
	})
	if err != nil {
		return CustomImageView{}, fmt.Errorf("publish custom image %s: %w", id, err)
	}
	if s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx)
	}
	return out, nil
}

func (s *CustomImageService) Deprecate(ctx context.Context, id string) (CustomImageView, error) {
	var out CustomImageView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		img, err = q.DeprecateCustomImage(ctx, sqlc.DeprecateCustomImageParams{TenantID: a.tenantID, ID: id})
		if err != nil {
			return notFoundOrCode(err, errs.CodeInvalidState, "the custom image is already deprecated")
		}
		if out, err = imageView(ctx, q, img); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deprecateCustomImage", ResourceType: "custom_image", ResourceID: id})
	})
	if err != nil {
		return CustomImageView{}, fmt.Errorf("deprecate custom image %s: %w", id, err)
	}
	return out, nil
}

type CustomImageScanReport struct {
	Build           CustomImageBuildView
	Summary         map[string]any
	Waiver          *CustomImageScanWaiver
	Vulnerabilities []domain.Vulnerability
}

type CustomImageScanWaiver struct {
	By     string    `json:"by"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

func scanWaiver(raw []byte) *CustomImageScanWaiver {
	if len(raw) == 0 {
		return nil
	}
	var w CustomImageScanWaiver
	if json.Unmarshal(raw, &w) != nil || w.By == "" {
		return nil
	}
	return &w
}

func (s *CustomImageService) GetScan(ctx context.Context, buildID, severity, layer string) (CustomImageScanReport, error) {
	var out CustomImageScanReport
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		b, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		var all []domain.Vulnerability
		if err := json.Unmarshal(b.ScanFindings, &all); err != nil {
			return err
		}
		out = CustomImageScanReport{Build: newCustomImageBuildView(b), Summary: map[string]any{}, Waiver: scanWaiver(b.ScanWaiver), Vulnerabilities: []domain.Vulnerability{}}
		if err := json.Unmarshal(b.ScanSummary, &out.Summary); err != nil {
			return err
		}
		for _, v := range all {
			if (severity == "" || v.Severity == severity) && (layer == "" || (layer == "base") == v.Base) {
				out.Vulnerabilities = append(out.Vulnerabilities, v)
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getCustomImageBuildScan", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID},
		})
	})
	if err != nil {
		return CustomImageScanReport{}, fmt.Errorf("get scan of %s: %w", buildID, err)
	}
	return out, nil
}

type TenantImagePolicyView struct {
	Policy    domain.ImagePolicy
	Effective domain.ScanPolicy
	Floor     domain.ScanPolicy
	Switches  domain.ImageSwitches
	SwitchMin domain.ImageSwitchFloor
}

func tenantImagePolicyView(ctx context.Context, q *sqlc.Queries, tenantID string) (TenantImagePolicyView, error) {
	settings, err := imageBuildSettings(ctx, q)
	if err != nil {
		return TenantImagePolicyView{}, err
	}
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return TenantImagePolicyView{}, err
	}
	p, err := domain.ParseImagePolicy(t.ImagePolicy)
	if err != nil {
		return TenantImagePolicyView{}, err
	}
	return TenantImagePolicyView{
		Policy: p, Effective: domain.EffectiveScanPolicy(settings, p), Floor: settings.PlatformScanFloor(),
		Switches: domain.EffectiveImageSwitches(settings, p), SwitchMin: settings.SwitchFloor(),
	}, nil
}

func (s *CustomImageService) GetImagePolicy(ctx context.Context) (TenantImagePolicyView, error) {
	var out TenantImagePolicyView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if !a.tenantAdmin && !hasProjectAdmin(a.roles) {
			return authz.CanTenant(a.p, authz.CustomImageManage)
		}
		var err error
		out, err = tenantImagePolicyView(ctx, q, a.tenantID)
		return err
	})
	if err != nil {
		return TenantImagePolicyView{}, fmt.Errorf("get image policy: %w", err)
	}
	return out, nil
}

func hasProjectAdmin(roles map[string]string) bool {
	for _, r := range roles {
		if r == authz.ProjectAdmin {
			return true
		}
	}
	return false
}

func (s *CustomImageService) SetImagePolicy(ctx context.Context, apply func(*domain.ImagePolicy)) (TenantImagePolicyView, error) {
	var out TenantImagePolicyView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if err := authz.CanTenant(a.p, authz.CustomImageManage); err != nil {
			return err
		}
		if err := q.LockTenantSettings(ctx, a.tenantID); err != nil {
			return err
		}
		t, err := q.GetTenant(ctx, a.tenantID)
		if err != nil {
			return err
		}
		p, err := domain.ParseImagePolicy(t.ImagePolicy)
		if err != nil {
			return err
		}
		before := p
		apply(&p)
		if !domain.ValidBlockSeverity(p.ScanBlockSeverity) {
			return invalidArgument("scan_block_severity", errors.New("must be CRITICAL, HIGH, MEDIUM, LOW or NONE"))
		}
		if field, err := p.ValidateSwitches(); err != nil {
			return invalidArgument(field, err)
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		if v := domain.CheckImagePolicyFloor(settings, p); len(v) > 0 {
			return errs.New(errs.CodeInvalidArgument, "the image policy is looser than the platform floor").
				WithDetails(map[string]any{"field": v[0].Field, "floor": v[0].Floor})
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if err := q.SetTenantImagePolicy(ctx, sqlc.SetTenantImagePolicyParams{ID: a.tenantID, ImagePolicy: raw}); err != nil {
			return err
		}
		if out, err = tenantImagePolicyView(ctx, q, a.tenantID); err != nil {
			return err
		}
		params := imagePolicyAuditParams(p)
		params["previous"] = imagePolicyAuditParams(before)
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setTenantImagePolicy", ResourceType: "tenant", ResourceID: a.tenantID, Params: params,
		})
	})
	if err != nil {
		return TenantImagePolicyView{}, fmt.Errorf("set image policy: %w", err)
	}
	return out, nil
}

func (s *PlatformService) GetImageBuildSettings(ctx context.Context) (domain.ImageBuildSettings, error) {
	var out domain.ImageBuildSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = imageBuildSettings(ctx, q)
		return err
	})
	return out, err
}

func (s *PlatformService) UpdateImageBuildSettings(ctx context.Context, apply func(*domain.ImageBuildSettings)) (domain.ImageBuildSettings, error) {
	var out domain.ImageBuildSettings
	err := s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		if err := q.LockPlatformSettings(ctx); err != nil {
			return err
		}
		in, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		before := in
		apply(&in)
		if err := in.Validate(); err != nil {
			return errs.New(errs.CodeInvalidArgument, err.Error()).WithDetails(map[string]any{"field": "image_build"})
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		row, err := q.SetImageBuildSettings(ctx, raw)
		if err != nil {
			return err
		}
		if out, err = domain.ParseImageBuildSettings(row.ImageBuild); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateImageBuildSettings", ResourceType: "platform_settings", ResourceID: "image_build",
			Params: map[string]any{"settings": in, "previous": before},
		})
	})
	return out, err
}
