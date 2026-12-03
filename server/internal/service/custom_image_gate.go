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

// 自定义镜像的扫描判定、豁免、重新扫描、在线验证与发布（CI4，plan-custom-images.md 第五、六节）。
//
// 构建机推送产物并回报 built 后，控制面在同一事务中：确认存储配额（推送后按层去重）→ 按租户策略叠加平台下限判定扫描结果
// （扫描失败一律阻断）→ 修订需要在线验证时用产物建验证实例（runtime_verifications 泛化，D-070），否则直接 succeeded。
// 只有 succeeded 的构建能让修订发布。

// imageVerificationActor 是镜像验证在审计中的系统主体。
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

// tenantScanPolicy 返回租户执行时的扫描策略（租户策略叠加平台下限）。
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

// gateBuiltImage 判定刚推送的构建（status = built）。
func gateBuiltImage(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild, scan domain.ScanResult,
	stripped []string, now time.Time,
) error {
	policy, err := tenantScanPolicy(ctx, q, b.TenantID)
	if err != nil {
		return err
	}
	if b.Trigger == domain.BuildTriggerRescan && b.SourceBuildID.Valid {
		// 重新扫描不重新规范化：沿用源构建去掉的文件列表。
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
	// 存储配额：推送后按层去重确认（构建机推送前已按同一口径预估，这里处理并发构建或预估之后的变化）。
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

// continueAfterScan 在扫描通过或豁免后决定在线验证：需要时建验证记录（构建为 verifying），否则构建成功。
func continueAfterScan(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild) error {
	verified, err := q.RevisionVerified(ctx, sqlc.RevisionVerifiedParams{TenantID: b.TenantID, CustomImageID: b.CustomImageID, Revision: b.Revision})
	if err != nil {
		return err
	}
	// 在线验证频率与"租户公用镜像必须验证"是租户开关（第 42、65 项，验证频率叠加平台下限）。
	policy, switches, err := tenantImageSwitches(ctx, q, b.TenantID)
	if err != nil {
		return err
	}
	if !domain.VerificationRequired(switches.VerificationMode, b.Trigger, verified) {
		return setBuildOutcome(ctx, q, rec, b, domain.BuildSucceeded, "", "", domain.VerificationSkipped, "")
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
	verifier, ok := domain.ResolveImageVerifier(domain.ImageVerifier{
		ProjectID: configured.ProjectID, OwnerID: configured.OwnerID, InstanceClass: configured.InstanceClass,
	}, img.ProjectID.String, b.CreatedBy.String)
	if !ok {
		if policy.RequireTenantImageVerification {
			// 租户要求租户公用镜像必须在线验证（第 65 项）：没有验证项目时拒绝，修订因此不能发布；设置后重新构建。
			return setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrVerificationNotConfigured,
				"online verification is required but the image has no verification project; set one in the image settings and build again",
				domain.VerificationSkipped, "")
		}
		// 租户公用镜像没有设置验证项目：只做构建机上的结构检查与冒烟（第 65 项默认）。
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
	v, err := q.CreateImageVerification(ctx, sqlc.CreateImageVerificationParams{
		ID: ids.New(ids.RuntimeVerification), RuntimeVersionID: b.RuntimeVersionID, TenantID: b.TenantID, Report: report,
		CreatedBy: createdBy, CustomImageBuildID: text(b.ID),
	})
	if err != nil {
		return err
	}
	return setBuildOutcome(ctx, q, rec, b, domain.BuildVerifying, "", "", domain.VerificationRunning, v.ID)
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

// finishImageVerification 记录镜像验证的结果（RuntimeVerificationService 在验证结束时调用，平台作用域）。
func finishImageVerification(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, v sqlc.RuntimeVerification, failure string) error {
	b, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: v.TenantID, ID: v.CustomImageBuildID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // 镜像或构建已删除
	}
	if err != nil {
		return err
	}
	if b.Status != domain.BuildVerifying || b.VerificationID.String != v.ID {
		return nil
	}
	if failure != "" {
		return setBuildOutcome(ctx, q, rec, b, domain.BuildRejected, domain.BuildErrVerificationFailed, failure, domain.VerificationFailed, v.ID)
	}
	return setBuildOutcome(ctx, q, rec, b, domain.BuildSucceeded, "", "", domain.VerificationPassed, v.ID)
}

// WaiveScan 豁免被扫描策略拒绝的构建（租户管理员，必须填写原因），之后进入在线验证或直接成功。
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

// Rescan 为已推送的产物排队一次重新扫描（新的构建记录，trigger = rescan，产物与源构建相同，不计构建分钟）。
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
		_ = s.enqueueBuild(ctx) // 派发失败不影响已排队的构建：周期清扫任务会再次派发
	}
	return out, nil
}

// Publish 发布修订：修订已批准（或不需要审批），并在已发布的 Runtime 版本上有成功的构建。rollout 是使用该镜像的实例换到
// 新构建的方式（on_next_start / when_idle，第 78 项），为空时取租户策略 revision_rollout。
func (s *CustomImageService) Publish(ctx context.Context, id string, revision int32, rollout string) (CustomImageView, error) {
	if revision <= 0 {
		return CustomImageView{}, invalidArgument("revision", errors.New("must be a revision number"))
	}
	if rollout != "" && !domain.ValidRevisionRollout(rollout) {
		return CustomImageView{}, invalidArgument("rollout", errors.New("must be on_next_start or when_idle"))
	}
	var out CustomImageView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, true)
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
		// 使用该镜像的实例换到新修订的构建（plan 3.3"修订变更"）：默认下次启动时（on-next-start，CI5）；when_idle 时运行中的实例
		// 在构建就绪且空闲后由发布计划的周期任务重启（第 78 项）。
		if rollout == "" {
			policy, _, err := tenantImageSwitches(ctx, q, a.tenantID)
			if err != nil {
				return err
			}
			rollout = policy.RevisionRollout
		}
		pending, err := q.MarkImageInstancesForRevision(ctx, sqlc.MarkImageInstancesForRevisionParams{
			TenantID: a.tenantID, CustomImageID: text(id), WhenIdle: rollout == domain.RevisionRolloutWhenIdle,
		})
		if err != nil {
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
	return out, nil
}

// Deprecate 弃用镜像：停止新选择，已使用的实例不受影响；再次发布修订会恢复为可用。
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
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.New(errs.CodeInvalidState, "the custom image is already deprecated")
		}
		if err != nil {
			return err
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

// CustomImageScanReport 是构建的漏洞扫描报告。
type CustomImageScanReport struct {
	// Build 只有构建记录的列（扫描摘要见 Summary）。
	Build           CustomImageBuildView
	Summary         map[string]any
	Waiver          *CustomImageScanWaiver
	Vulnerabilities []domain.Vulnerability
}

// CustomImageScanWaiver 是扫描豁免。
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

// GetScan 返回构建的扫描报告（能管理该镜像的角色；读取写审计）。severity 与 layer（base / added）只筛选明细。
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

// 租户镜像策略与平台构建设置

// TenantImagePolicyView 是租户镜像策略、执行时的扫描策略与平台下限，以及执行时的镜像开关与平台限制（2026-10-24）。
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

// GetImagePolicy 返回租户镜像策略（租户管理员与项目管理员）。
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

// SetImagePolicy 设置租户镜像策略（租户管理员）：不得比平台下限宽松。apply 在当前策略上修改（接口省略的开关保持当前值）。
func (s *CustomImageService) SetImagePolicy(ctx context.Context, apply func(*domain.ImagePolicy)) (TenantImagePolicyView, error) {
	var out TenantImagePolicyView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if err := authz.CanTenant(a.p, authz.CustomImageManage); err != nil {
			return err
		}
		// 省略的开关保持当前值：加行锁后读取（第 330 项）。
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

// GetImageBuildSettings 返回平台的镜像构建设置（超级管理员）。
func (s *PlatformService) GetImageBuildSettings(ctx context.Context) (domain.ImageBuildSettings, error) {
	var out domain.ImageBuildSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = imageBuildSettings(ctx, q)
		return err
	})
	return out, err
}

// UpdateImageBuildSettings 修改平台的镜像构建设置（超级管理员），写审计。apply 在当前设置上修改：接口给出的字段整体替换，
// 省略的镜像开关保持当前值。
func (s *PlatformService) UpdateImageBuildSettings(ctx context.Context, apply func(*domain.ImageBuildSettings)) (domain.ImageBuildSettings, error) {
	var out domain.ImageBuildSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		// 省略的字段保持当前值：加行锁后读取（第 330 项）。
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
