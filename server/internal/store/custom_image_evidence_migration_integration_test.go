//go:build integration

package store

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCustomImageEvidenceMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, tenant, db, migrator := sandboxTemplateMigrationDB(t)
	_, err := migrator.DownTo(ctx, 20261224125500-1)
	require.NoError(t, err)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO runtime_versions (id,version,image_ref,t3_version,status)
		SELECT id, id, 'r.test/rt@sha256:' || repeat(digit,64), '1.0.0','published'
		FROM (VALUES ('rt-1.0.0','1'),('rt-2.0.0','2')) AS r(id,digit)`)
	exec(`INSERT INTO custom_images (id,tenant_id,key,name) VALUES ('image',$1,'image','image')`, tenant)
	exec(`INSERT INTO custom_image_revisions (tenant_id,custom_image_id,revision,spec,spec_hash,dockerfile,approval_status)
		SELECT $1,'image',n,'{}',repeat('a',64),'','not_required' FROM generate_series(1,2) AS n`, tenant)
	exec(`INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,
			trigger,status,image_ref,verification_status,verification_id)
		SELECT b.id,$1,'image',b.revision,r.id,r.image_ref,b.trigger,'succeeded','r.test/img@sha256:' || repeat('3',64),
			CASE WHEN b.id='first' THEN 'passed' ELSE 'skipped' END, CASE WHEN b.id='first' THEN 'proof' END
		FROM (VALUES ('first',1,'manual','rt-1.0.0'), ('reuse',1,'manual','rt-1.0.0'),
			('other-runtime',1,'manual','rt-2.0.0'), ('auto',1,'runtime_published','rt-1.0.0'),
			('no-prior-proof',2,'manual','rt-1.0.0')) AS b(id,revision,trigger,runtime_id)
		JOIN runtime_versions r ON r.id=b.runtime_id`, tenant)
	exec(`INSERT INTO runtime_verifications (id,tenant_id,runtime_version_id,status,created_by,custom_image_build_id,finished_at)
		SELECT 'proof',$1,runtime_version_id,'passed','test',id,created_at FROM custom_image_builds WHERE id='first'`, tenant)
	exec(`UPDATE custom_image_builds SET platform='linux/arm64',created_at=created_at-interval '1 minute',
        finished_at=now() WHERE id='reuse'`)
	exec(`UPDATE custom_image_builds SET created_at=now()-interval '2 hours',
        finished_at=now()-interval '1 hour', updated_at=now()-interval '1 hour' WHERE id='no-prior-proof'`)
	_, err = migrator.Up(ctx)
	require.NoError(t, err)
	check := func(want string) {
		t.Helper()
		var got string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT string_agg(id, ',' ORDER BY id)
			FROM usable_custom_image_builds WHERE tenant_id=$1`, tenant).Scan(&got))
		require.Equal(t, want, got)
	}
	check("auto,first,no-prior-proof,reuse")
	exec(`INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,
            trigger,status,image_ref,platform,verification_status,verification_id,finished_at)
        SELECT 'later',tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,
            'manual','succeeded',image_ref,'linux/arm64','passed','later-proof',now()
        FROM custom_image_builds WHERE id='no-prior-proof'`)
	exec(`INSERT INTO runtime_verifications (id,tenant_id,runtime_version_id,status,created_by,custom_image_build_id,finished_at)
        SELECT 'later-proof',tenant_id,runtime_version_id,'passed','test',id,now() FROM custom_image_builds WHERE id='later'`)
	check("auto,first,later,no-prior-proof,reuse")
	for _, tag := range []string{"amd64-1", "amd64-2"} {
		require.NoError(t, s.WithTenant(ctx, tenant, "", func(q *sqlc.Queries) error {
			n, err := q.SetImageBuildTag(ctx, sqlc.SetImageBuildTagParams{TenantID: tenant, ID: "no-prior-proof", ImageTag: tag})
			require.Equal(t, int64(1), n)
			return err
		}))
		check("auto,first,later,no-prior-proof,reuse")
	}
	exec(`INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,
			trigger,status,image_ref,verification_status,created_at,finished_at,scan_status,scan_waiver)
		SELECT x.id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,
			'manual','succeeded',image_ref,'skipped',created_at,finished_at,'waived',jsonb_build_object('at',x.at_time)
		FROM custom_image_builds b CROSS JOIN (VALUES
			('audit-waiver','invalid'),('legacy-waiver',to_char(now() AT TIME ZONE 'UTC' + interval '1 minute','YYYY-MM-DD"T"HH24:MI:SS"Z"'))
		) x(id,at_time) WHERE b.id='no-prior-proof'`)
	exec(`INSERT INTO audit_logs (id,tenant_id,actor_type,actor_id,action,resource_type,resource_id,params_digest,result)
		VALUES ('waiver-gate',$1,'system','image-build','gateCustomImageBuild','custom_image_build','audit-waiver',
			'{"status":"succeeded","verification_status":"skipped"}','success')`, tenant)
	check("audit-waiver,auto,first,later,legacy-waiver,no-prior-proof,reuse")
	exec(`UPDATE runtime_versions SET metadata_revision=1 WHERE id='rt-1.0.0'`)
	check("auto,no-prior-proof")
	exec(`UPDATE custom_image_builds SET verification_exempt=true WHERE id='other-runtime'`)
	check("auto,no-prior-proof,other-runtime")

	exec(`UPDATE runtime_verifications SET finished_at='2026-12-24 12:00:00.500000Z' WHERE id='proof'`)
	exec(`INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,
			trigger,status,image_ref,verification_status,created_at,finished_at,scan_status,scan_waiver)
		SELECT x.id,b.tenant_id,b.custom_image_id,1,r.id,r.image_ref,
			'manual','succeeded',b.image_ref,'skipped','2026-12-24 11:50Z','2026-12-24 11:51Z',
			'waived',jsonb_build_object('at',x.at_time)
		FROM custom_image_builds b CROSS JOIN (VALUES
			('same-second','rt-1.0.0','2026-12-24T12:00:00Z'),
			('after-proof-local','rt-1.0.0','2026-12-24T12:00:00.800000Z'),
			('same-second-cross','rt-2.0.0','2026-12-24T12:00:00Z'),
			('after-proof','rt-2.0.0','2026-12-24T12:00:00.800000Z'),
			('before-proof','rt-2.0.0','2026-12-24T12:00:00.200000Z'),
			('previous-second','rt-2.0.0','2026-12-24T11:59:59Z'),
			('bad-waiver','rt-2.0.0','2026-02-31T12:00:00Z'),
			('exact-audit','rt-2.0.0','2026-12-24T12:00:00Z')
		) x(id,runtime_id,at_time) JOIN runtime_versions r ON r.id=x.runtime_id WHERE b.id='first'`)
	exec(`INSERT INTO audit_logs (id,tenant_id,actor_type,actor_id,action,resource_type,resource_id,params_digest,result,created_at)
		VALUES ('exact-gate',$1,'system','image-build','gateCustomImageBuild','custom_image_build','exact-audit',
			'{"status":"succeeded","verification_status":"skipped"}','success','2026-12-24 12:00:00.200000Z')`, tenant)
	checkWaived := func(want string) {
		t.Helper()
		var waived string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT string_agg(u.id, ',' ORDER BY u.id)
			FROM usable_custom_image_builds u JOIN custom_image_builds b ON b.id=u.id
			WHERE b.tenant_id=$1 AND b.revision=1 AND b.scan_status='waived'`, tenant).Scan(&waived))
		require.Equal(t, want, waived)
	}
	checkWaived("before-proof,exact-audit,previous-second")
	exec(`UPDATE runtime_verifications SET metadata_revision=1 WHERE id='proof'`)
	checkWaived("after-proof-local,before-proof,exact-audit,previous-second")
}
