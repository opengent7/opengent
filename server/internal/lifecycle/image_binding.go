package lifecycle

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func LockUsableImageBuild(ctx context.Context, q *sqlc.Queries, tenantID, buildID string) (sqlc.CustomImageBuild, error) {
	if _, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: tenantID, ID: buildID}); err != nil {
		return sqlc.CustomImageBuild{}, err
	}
	return q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: tenantID, ID: buildID})
}

func LockImageBuildForBinding(ctx context.Context, q *sqlc.Queries, tenantID, projectID, imageID string, chosen domain.ImageBuildCandidate) (bool, error) {
	build, err := LockUsableImageBuild(ctx, q, tenantID, chosen.BuildID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return build.CustomImageID == imageID && (!build.ProjectID.Valid || build.ProjectID.String == projectID) &&
		build.RuntimeVersionID == chosen.RuntimeVersionID && build.Platform == chosen.Platform && build.ImageRef == chosen.ImageRef, nil
}
