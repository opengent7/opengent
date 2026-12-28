//go:build integration

package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuntimeFeatureExtensionsMigration(t *testing.T) {
	t.Parallel()
	const version = 20261224092000
	ctx := t.Context()
	_, _, db, migrator := sandboxTemplateMigrationDB(t)
	_, err := migrator.DownTo(ctx, version-1)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, features)
		VALUES ('feature-test', 'rt-1.0.0', 'r.test/rt@sha256:'||repeat('a',64), '1.0.0', ARRAY['managed_policy'])`)
	require.NoError(t, err)
	const extend = `UPDATE runtime_versions SET features = features ||
		ARRAY['run_verify','hermetic_egress','pre_pr_gate','provider_hot_reload'] WHERE id = 'feature-test'`
	_, err = db.ExecContext(ctx, extend)
	require.ErrorContains(t, err, "runtime_versions_features_check")
	_, err = migrator.Up(ctx)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, extend)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE runtime_versions SET features = ARRAY['unknown'] WHERE id = 'feature-test'`)
	require.ErrorContains(t, err, "runtime_versions_features_check")
	_, err = migrator.DownTo(ctx, version-1)
	require.ErrorContains(t, err, "runtime_versions_features_check")
	var features string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT array_to_string(features, ',') FROM runtime_versions WHERE id = 'feature-test'`).Scan(&features))
	require.Equal(t, "managed_policy,run_verify,hermetic_egress,pre_pr_gate,provider_hot_reload", features)
	_, err = db.ExecContext(ctx, `UPDATE runtime_versions SET features = ARRAY['managed_policy'] WHERE id = 'feature-test'`)
	require.NoError(t, err)
	_, err = migrator.DownTo(ctx, version-1)
	require.NoError(t, err)
	_, err = migrator.Up(ctx)
	require.NoError(t, err)
}
