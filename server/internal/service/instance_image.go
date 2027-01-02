package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const imageActor = "image-build"

func imageOption(img sqlc.CustomImage, projectID string) domain.ImageOption {
	return domain.ImageOption{
		ID: img.ID, Published: img.PublishedRevision.Valid, Active: img.Status == domain.CustomImageActive,
		Available: availableTo(img, projectID),
	}
}

func imageNotSelectable(field, imageID, reason string) error {
	return errs.New(errs.CodeInvalidArgument, "the custom image cannot be selected for this project").
		WithDetails(map[string]any{"field": field, "custom_image_id": imageID, "reason": reason})
}

func imageNotReady(ctx context.Context, q *sqlc.Queries, img sqlc.CustomImage, runtimeID, platform string) error {
	details := map[string]any{"custom_image_id": img.ID, "runtime_version_id": runtimeID, "build_status": ""}
	if img.PublishedRevision.Valid && platform != "" {
		b, err := q.GetLatestImageBuildFor(ctx, sqlc.GetLatestImageBuildForParams{
			TenantID: img.TenantID, CustomImageID: img.ID, Revision: img.PublishedRevision.Int32, RuntimeVersionID: runtimeID, Platform: platform,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			details["build_status"], details["build_id"] = b.Status, b.ID
		}
	}
	return errs.New(errs.CodeImageNotReady, "the custom image has no usable build for this runtime version yet").WithDetails(details)
}

func loadSelectableImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, tenantID, projectID, imageID, field string) (sqlc.CustomImage, error) {
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: imageID})
	if err != nil {
		return img, notFoundOr(err, "custom image")
	}
	a, err := newImageAccess(ctx, q, tenantID, p)
	if err != nil {
		return img, err
	}
	if !a.visible(img) {
		return img, errs.NotFound("custom image")
	}
	if reason := imageOption(img, projectID).Unselectable(); reason != "" {
		return img, imageNotSelectable(field, img.ID, reason)
	}
	return img, nil
}

func optionalImage(ctx context.Context, q *sqlc.Queries, tenantID string, id pgtype.Text, projectID string) (*domain.ImageOption, error) {
	if !id.Valid || id.String == "" {
		return nil, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: id.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o := imageOption(img, projectID)
	return &o, nil
}

type createImageResult struct {
	build     domain.ImageBuildCandidate
	image     sqlc.CustomImage
	selection domain.ImageSelection
}

func resolveCreateImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, role string, project sqlc.Project,
	requested string, standard bool, targetID, targetType string, defaultRuntime sqlc.RuntimeVersion, checkTarget func() error,
) (createImageResult, error) {
	var out createImageResult
	defaults, err := q.ListTenantImageDefaults(ctx, sqlc.ListTenantImageDefaultsParams{TenantID: project.TenantID, ProjectID: project.ID})
	if err != nil {
		return out, err
	}
	req := domain.ImageRequest{ChoiceAllowed: true, Standard: standard}
	if standard {
		req.StandardAllowed = authz.CanChooseStandardImage(p, role, defaults.MemberImageChoice, defaults.StandardImageChoice) == nil
	}
	if requested != "" {
		if err := authz.CanChooseCustomImage(p, role, defaults.MemberImageChoice); err != nil {
			return out, err
		}
		img, err := loadSelectableImage(ctx, q, p, project.TenantID, project.ID, requested, "custom_image_id")
		if err != nil {
			return out, err
		}
		o := imageOption(img, project.ID)
		req.Explicit = &o
	}
	if req.ProjectDefault, err = optionalImage(ctx, q, project.TenantID, defaults.ProjectDefault, project.ID); err != nil {
		return out, err
	}
	if req.TenantDefault, err = optionalImage(ctx, q, project.TenantID, defaults.TenantDefault, project.ID); err != nil {
		return out, err
	}
	sel, err := domain.SelectInstanceImage(req)
	var nse *domain.ImageNotSelectableError
	switch {
	case errors.As(err, &nse):
		return out, imageNotSelectable("custom_image_id", nse.ImageID, nse.Reason)
	case errors.Is(err, domain.ErrImageChoiceDisabled):
		return out, authz.CanChooseCustomImage(p, role, false)
	case errors.Is(err, domain.ErrStandardImageChoiceDisabled):
		return out, authz.CanChooseStandardImage(p, role, defaults.MemberImageChoice, defaults.StandardImageChoice)
	case err != nil:
		return out, err
	}
	out.selection = sel
	if sel.ImageID == "" {
		return out, nil
	}
	if checkTarget != nil {
		if err := checkTarget(); err != nil {
			return out, err
		}
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: project.TenantID, ID: sel.ImageID})
	if err != nil {
		return out, err
	}
	configured, err := lifecycle.ImageBuildPlatforms(ctx, q)
	if err != nil {
		return out, err
	}
	var arches []string
	if targetID != "" {
		if targetType == "sandbox" {
			arches = []string{domain.SandboxImageArch}
		} else {
			rows, err := q.ListTargetNodesArchAndCluster(ctx, sqlc.ListTargetNodesArchAndClusterParams{TenantID: project.TenantID, TargetID: targetID})
			if err != nil {
				return out, err
			}
			for _, r := range rows {
				for _, a := range lifecycle.CandidateArches(r.Arch, r.Cluster) {
					if !slices.Contains(arches, a) {
						arches = append(arches, a)
					}
				}
			}
		}
	}
	platforms := domain.InstancePlatforms(configured, arches)
	cands, err := lifecycle.LoadImageBuilds(ctx, q, img.TenantID, img.ID, img.PublishedRevision.Int32)
	if err != nil {
		return out, err
	}
	build, ok := domain.PickNewInstanceBuild(cands, defaultRuntime.ID, platforms)
	if !ok {
		first := ""
		if len(platforms) > 0 {
			first = platforms[0]
		}
		return out, imageNotReady(ctx, q, img, defaultRuntime.ID, first)
	}
	out.build, out.image = build, img
	return out, nil
}

func lockCreateImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, projectID string, resolved createImageResult) error {
	img, build := resolved.image, resolved.build
	rv, err := q.LockVerificationRuntime(ctx, build.RuntimeVersionID)
	if err != nil {
		return err
	}
	ok, err := lifecycle.LockImageBuildForBinding(ctx, q, img.TenantID, projectID, img.ID, build)
	if err != nil {
		return err
	}
	current, err := loadSelectableImage(ctx, q, p, img.TenantID, projectID, img.ID, "custom_image_id")
	if err != nil {
		return err
	}
	if !ok || rv.Status != domain.RuntimePublished || current.PublishedRevision != img.PublishedRevision {
		return imageNotReady(ctx, q, current, build.RuntimeVersionID, build.Platform)
	}
	return nil
}

func lockRecoveryImageBuild(ctx context.Context, q *sqlc.Queries, projectID string, img sqlc.CustomImage, build domain.ImageBuildCandidate) error {
	ok, err := lifecycle.LockImageBuildForBinding(ctx, q, img.TenantID, projectID, img.ID, build)
	if err != nil {
		return err
	}
	current, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: img.TenantID, ID: img.ID})
	if err != nil {
		return notFoundOr(err, "custom image")
	}
	if !ok || current.PublishedRevision != img.PublishedRevision {
		return imageNotReady(ctx, q, current, build.RuntimeVersionID, build.Platform)
	}
	return nil
}

func skippedParams(s []domain.SkippedImage) []map[string]string {
	out := make([]map[string]string, 0, len(s))
	for _, k := range s {
		out = append(out, map[string]string{"source": k.Source, "custom_image_id": k.ImageID, "reason": k.Reason})
	}
	return out
}

func queueSystemBuild(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, img sqlc.CustomImage, rv sqlc.RuntimeVersion, platform, trigger string,
) (*sqlc.CustomImageBuild, error) {
	if !img.PublishedRevision.Valid || platform == "" {
		return nil, nil
	}
	b, err := q.QueueImageBuild(ctx, sqlc.QueueImageBuildParams{
		ID: ids.New(ids.CustomImageBuild), TenantID: img.TenantID, ProjectID: img.ProjectID, CustomImageID: img.ID,
		Revision: img.PublishedRevision.Int32, RuntimeVersionID: rv.ID, BaseImageRef: rv.ImageRef, Platform: platform, Trigger: trigger,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, rec.Record(ctx, q, audit.Entry{
		TenantID: img.TenantID, ActorType: audit.ActorSystem, ActorID: imageActor, Action: "rebuildCustomImage",
		ResourceType: "custom_image", ResourceID: img.ID,
		Params: map[string]any{"build_id": b.ID, "revision": b.Revision, "runtime_version_id": rv.ID, "platform": platform, "trigger": trigger},
	})
}

func imageBuildState(ctx context.Context, q *sqlc.Queries, img sqlc.CustomImage, runtimeID, platform string, ready bool) (domain.ImageBuildState, error) {
	st := domain.ImageBuildState{Ready: ready}
	if ready || !img.PublishedRevision.Valid || platform == "" {
		return st, nil
	}
	b, err := q.GetLatestImageBuildFor(ctx, sqlc.GetLatestImageBuildForParams{
		TenantID: img.TenantID, CustomImageID: img.ID, Revision: img.PublishedRevision.Int32, RuntimeVersionID: runtimeID, Platform: platform,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	st.LatestStatus = b.Status
	return st, nil
}

const runtimeRebuildBatchSize = 500

func dedupeNonEmptyPlatforms(platforms []string) []string {
	out := make([]string, 0, len(platforms))
	for _, p := range platforms {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

type runtimeRebuildCandidate struct {
	tenantID      string
	projectID     pgtype.Text
	customImageID string
	revision      int32
	platform      string
}

type runtimeRebuildInserted struct {
	id            string
	tenantID      string
	customImageID string
	revision      int32
	platform      string
}

func (s *RuntimeRolloutService) queueRuntimeRebuildsBatchTx(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	rv sqlc.RuntimeVersion,
	platforms []string,
) (int, error) {
	rows, err := tx.Query(ctx, `
SELECT ci.tenant_id, ci.project_id, ci.id, ci.published_revision, p.platform
FROM custom_images ci
CROSS JOIN unnest($1::text[]) WITH ORDINALITY AS p(platform, ord)
WHERE ci.auto_rebuild
  AND ci.published_revision IS NOT NULL
  AND NOT EXISTS (
      SELECT 1
      FROM custom_image_builds b
      JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
      WHERE b.tenant_id = ci.tenant_id
        AND b.custom_image_id = ci.id
        AND b.revision = ci.published_revision
        AND b.runtime_version_id = $2
        AND b.platform = p.platform
        AND u.runtime_status IN ('published', 'deprecated')
  )
ORDER BY ci.tenant_id, ci.id, p.ord`,
		platforms, rv.ID,
	)
	if err != nil {
		return 0, err
	}
	var cands []runtimeRebuildCandidate
	for rows.Next() {
		var c runtimeRebuildCandidate
		if err := rows.Scan(&c.tenantID, &c.projectID, &c.customImageID, &c.revision, &c.platform); err != nil {
			rows.Close()
			return 0, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(cands) == 0 {
		return 0, nil
	}
	queued := 0
	for start := 0; start < len(cands); start += runtimeRebuildBatchSize {
		end := min(start+runtimeRebuildBatchSize, len(cands))
		chunk := cands[start:end]
		n := len(chunk)
		buildIDs := make([]string, n)
		tenantIDs := make([]string, n)
		projectIDs := make([]string, n)
		imageIDs := make([]string, n)
		revisions := make([]int32, n)
		plats := make([]string, n)
		for i, c := range chunk {
			buildIDs[i] = ids.New(ids.CustomImageBuild)
			tenantIDs[i] = c.tenantID
			if c.projectID.Valid {
				projectIDs[i] = c.projectID.String
			}
			imageIDs[i] = c.customImageID
			revisions[i] = c.revision
			plats[i] = c.platform
		}
		insRows, err := tx.Query(ctx, `
INSERT INTO custom_image_builds (
    id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, created_by
)
SELECT u.id, u.tenant_id, NULLIF(u.project_id, ''), u.custom_image_id, u.revision, $6, $7, u.platform, $8, NULL
FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::int4[], $9::text[])
     AS u(id, tenant_id, project_id, custom_image_id, revision, platform)
ON CONFLICT (custom_image_id, revision, runtime_version_id, platform)
    WHERE status IN ('queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying') DO NOTHING
RETURNING id, tenant_id, custom_image_id, revision, platform`,
			buildIDs, tenantIDs, projectIDs, imageIDs, revisions,
			rv.ID, rv.ImageRef, domain.BuildTriggerRuntimePublished, plats,
		)
		if err != nil {
			return queued, err
		}
		inserted := make([]runtimeRebuildInserted, 0, n)
		for insRows.Next() {
			var ins runtimeRebuildInserted
			if err := insRows.Scan(&ins.id, &ins.tenantID, &ins.customImageID, &ins.revision, &ins.platform); err != nil {
				insRows.Close()
				return queued, err
			}
			inserted = append(inserted, ins)
		}
		insRows.Close()
		if err := insRows.Err(); err != nil {
			return queued, err
		}
		if len(inserted) == 0 {
			continue
		}
		entries := make([]audit.Entry, len(inserted))
		for i, ins := range inserted {
			entries[i] = audit.Entry{
				TenantID:     ins.tenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      imageActor,
				Action:       "rebuildCustomImage",
				ResourceType: "custom_image",
				ResourceID:   ins.customImageID,
				Params: map[string]any{
					"build_id":           ins.id,
					"revision":           ins.revision,
					"runtime_version_id": rv.ID,
					"platform":           ins.platform,
					"trigger":            domain.BuildTriggerRuntimePublished,
				},
			}
		}
		if err := s.audit.RecordBatch(ctx, q, entries); err != nil {
			return queued, err
		}
		queued += len(inserted)
	}
	return queued, nil
}

func (s *RuntimeRolloutService) QueueRuntimeRebuilds(ctx context.Context, rv sqlc.RuntimeVersion) (int, error) {
	if !s.buildEnabled || rv.Status != domain.RuntimePublished {
		return 0, nil
	}
	queued := 0
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		queued = 0
		platforms, err := lifecycle.ImageBuildPlatforms(ctx, q)
		if err != nil {
			return err
		}
		platforms = dedupeNonEmptyPlatforms(platforms)
		if len(platforms) == 0 {
			return nil
		}
		if tx != nil {
			n, err := s.queueRuntimeRebuildsBatchTx(ctx, q, tx, rv, platforms)
			queued = n
			return err
		}
		imgs, err := q.ListAutoRebuildImages(ctx)
		if err != nil {
			return err
		}
		for _, img := range imgs {
			cands, err := lifecycle.LoadImageBuilds(ctx, q, img.TenantID, img.ID, img.PublishedRevision.Int32)
			if err != nil {
				return err
			}
			for _, p := range platforms {
				if _, ok := domain.PickImageBuild(cands, rv.ID, []string{p}); ok {
					continue
				}
				b, err := queueSystemBuild(ctx, q, s.audit, img, rv, p, domain.BuildTriggerRuntimePublished)
				if err != nil {
					return err
				}
				if b != nil {
					queued++
				}
			}
		}
		return nil
	})
	if err != nil {
		return queued, fmt.Errorf("queue rebuilds for runtime %s: %w", rv.ID, err)
	}
	if queued > 0 && s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx)
	}
	return queued, nil
}

type UpgradeInput struct {
	RuntimeVersionID string
	SetImage         bool
	CustomImageID    string
}

type upgradeTarget struct {
	imageID  string
	same     bool
	ready    bool
	img      sqlc.CustomImage
	platform string
}

func upgradeImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, inst sqlc.AgentInstance, in UpgradeInput, rv sqlc.RuntimeVersion) (upgradeTarget, error) {
	target := inst.CustomImageID.String
	if in.SetImage {
		target = in.CustomImageID
		if target != inst.CustomImageID.String {
			role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return upgradeTarget{}, err
			}
			project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
			if err != nil {
				return upgradeTarget{}, err
			}
			if target == "" {
				if err := authz.CanChooseStandardImage(p, role, project.MemberImageChoice, project.StandardImageChoice); err != nil {
					if errs.From(err).Code == errs.CodeNotFound {
						return upgradeTarget{}, errs.New(errs.CodePermissionDenied, "the project does not allow members to choose the standard image").
							WithDetails(map[string]any{"field": "custom_image_id", "reason": "standard_image_choice_disabled"})
					}
					return upgradeTarget{}, err
				}
			} else {
				if err := authz.CanChooseCustomImage(p, role, project.MemberImageChoice); err != nil {
					if errs.From(err).Code == errs.CodeNotFound {
						return upgradeTarget{}, errs.New(errs.CodePermissionDenied, "the project does not allow members to choose an image").
							WithDetails(map[string]any{"field": "custom_image_id", "reason": domain.ImageChoiceBlocked})
					}
					return upgradeTarget{}, err
				}
				if _, err := loadSelectableImage(ctx, q, p, inst.TenantID, inst.ProjectID, target, "custom_image_id"); err != nil {
					return upgradeTarget{}, err
				}
			}
		}
	}
	if target == "" {
		return upgradeTarget{same: !inst.CustomImageID.Valid && rv.ID == inst.RuntimeVersionID, ready: true}, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: target})
	if err != nil {
		return upgradeTarget{}, err
	}
	build, platform, ok, err := lifecycle.ImageBuildFor(ctx, q, inst, img, rv.ID)
	if err != nil {
		return upgradeTarget{}, err
	}
	out := upgradeTarget{imageID: target, ready: ok, img: img, platform: platform}
	if ok {
		out.same = rv.ID == inst.RuntimeVersionID && inst.CustomImageBuildID.Valid && inst.CustomImageBuildID.String == build.BuildID
	}
	return out, nil
}

type ProjectImages struct {
	Items                                  []ProjectImageView
	ProjectDefault, TenantDefault          string
	EffectiveDefault, EffectiveSource      string
	MemberImageChoice                      bool
	CanChoose                              bool
	StandardImageChoice, CanChooseStandard bool
}

func optionalImageFromMap(byID map[string]sqlc.CustomImage, id pgtype.Text, projectID string) *domain.ImageOption {
	if !id.Valid || id.String == "" {
		return nil
	}
	img, ok := byID[id.String]
	if !ok {
		return nil
	}
	o := imageOption(img, projectID)
	return &o
}

func (s *CustomImageService) ListProjectImages(ctx context.Context, projectID string) (ProjectImages, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return ProjectImages{}, fmt.Errorf("list images of project %s: %w", projectID, err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}

	var (
		project  sqlc.Project
		role     string
		rows     []sqlc.CustomImage
		defaults sqlc.ListTenantImageDefaultsRow
	)
	steps := []func(q *sqlc.Queries) error{
		func(q *sqlc.Queries) error {
			proj, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
			if err != nil {
				return notFoundOr(err, "project")
			}
			project = proj
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: sc.TenantID, ProjectID: projectID, UserID: p.UserID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return authz.CanProject(p, "", authz.ProjectRead)
				}
				return err
			}
			if err := authz.CanProject(p, r, authz.ProjectRead); err != nil {
				return err
			}
			role = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListCustomImages(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			rows = r
			return nil
		},
		func(q *sqlc.Queries) error {
			d, err := q.ListTenantImageDefaults(ctx, sqlc.ListTenantImageDefaultsParams{
				TenantID: sc.TenantID, ProjectID: projectID,
			})
			if err != nil {
				return err
			}
			defaults = d
			return nil
		},
	}
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return ProjectImages{}, fmt.Errorf("list images of project %s: %w", projectID, err)
	}

	byID := make(map[string]sqlc.CustomImage, len(rows))
	out := ProjectImages{
		Items:               []ProjectImageView{},
		ProjectDefault:      defaults.ProjectDefault.String,
		TenantDefault:       defaults.TenantDefault.String,
		MemberImageChoice:   defaults.MemberImageChoice,
		StandardImageChoice: defaults.StandardImageChoice,
	}
	for _, r := range rows {
		byID[r.ID] = r
		if imageOption(r, project.ID).Unselectable() == "" {
			out.Items = append(out.Items, newProjectImageView(r))
		}
	}
	req := domain.ImageRequest{
		ProjectDefault: optionalImageFromMap(byID, defaults.ProjectDefault, project.ID),
		TenantDefault:  optionalImageFromMap(byID, defaults.TenantDefault, project.ID),
	}
	sel, err := domain.SelectInstanceImage(req)
	if err != nil {
		return ProjectImages{}, fmt.Errorf("list images of project %s: %w", projectID, err)
	}
	out.EffectiveDefault, out.EffectiveSource = sel.ImageID, sel.Source
	out.CanChoose = authz.CanChooseCustomImage(p, role, defaults.MemberImageChoice) == nil
	out.CanChooseStandard = authz.CanChooseStandardImage(p, role, defaults.MemberImageChoice, defaults.StandardImageChoice) == nil
	return out, nil
}

func checkDefaultImage(ctx context.Context, q *sqlc.Queries, tenantID, projectID, imageID, field string) error {
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: imageID})
	if err != nil {
		return notFoundOr(err, "custom image")
	}
	if projectID == "" {
		if img.ProjectID.Valid {
			return imageNotSelectable(field, img.ID, domain.ImageNotAvailable)
		}
		o := imageOption(img, "")
		o.Available = true
		if reason := o.Unselectable(); reason != "" {
			return imageNotSelectable(field, img.ID, reason)
		}
		return nil
	}
	if reason := imageOption(img, projectID).Unselectable(); reason != "" {
		return imageNotSelectable(field, img.ID, reason)
	}
	return nil
}

func (s *RuntimeRolloutService) imageDecision(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, runtimeID string,
	blocked bool, waitingSince, now time.Time,
) (action, reason string, err error) {
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ImageActionWait, "", nil
	}
	if err != nil {
		return "", "", err
	}
	_, platform, ok, err := lifecycle.ImageBuildFor(ctx, q, inst, img, runtimeID)
	if err != nil {
		return "", "", err
	}
	st, err := imageBuildState(ctx, q, img, runtimeID, platform, ok)
	if err != nil {
		return "", "", err
	}
	if !img.PublishedRevision.Valid && !ok {
		st.LatestStatus = domain.BuildFailed
	}
	var policy domain.BlockedImagePolicy
	if blocked {
		_, switches, err := tenantImageSwitches(ctx, q, inst.TenantID)
		if err != nil {
			return "", "", err
		}
		policy = switches.BlockedPolicy()
	}
	action, reason = domain.DecideImageUpgrade(st, s.buildEnabled, blocked, policy, waitingSince, now)
	if action == domain.ImageActionQueue {
		rv, err := q.GetRuntimeVersion(ctx, runtimeID)
		if err != nil {
			return "", "", err
		}
		trigger := domain.BuildTriggerRuntimePublished
		if blocked {
			trigger = domain.BuildTriggerRuntimeBlocked
		}
		if _, err := queueSystemBuild(ctx, q, s.audit, img, rv, platform, trigger); err != nil {
			return "", "", err
		}
		action = domain.ImageActionWait
	}
	return action, reason, nil
}

func (s *RuntimeRolloutService) imageReady(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, runtimeID string,
	blocked bool, since, now time.Time,
) (bool, error) {
	action, _, err := s.imageDecision(ctx, q, inst, runtimeID, blocked, since, now)
	return action == domain.ImageActionReady, err
}
