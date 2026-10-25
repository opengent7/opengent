package daytona_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
)

const (
	regHost     = "registry.opengent.example"
	tenantScope = regHost + "/opengent/t-tnt1"
	customImage = tenantScope + "/tools@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	otherImage  = regHost + "/opengent/t-tnt2/tools@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// privateFake 让 tenantScope 下的镜像只能以当前有效的机器人凭据拉取（模拟平台仓库的 token 接口：凭据按租户限定）。
func privateFake(f *daytonatest.Server, valid map[string]string) {
	f.PrivatePrefix = regHost + "/"
	f.PullAuth = func(image, user, pass string) bool {
		return strings.HasPrefix(image, tenantScope+"/") && valid[user] == pass && pass != ""
	}
}

func customReq(id string, auth *provider.RegistryAuth) provider.EnsureRequest {
	r := ensureReq(id)
	r.Image, r.RegistryAuth = customImage, auth
	return r
}

// 自定义镜像（M7-8）：平台仓库以该租户前缀登记为组织的镜像仓库（机器人凭据），snapshot 按构建 × 规格 × 区域准备。
func TestCustomImageRegistersTheTenantRegistryAndBuildsASnapshotPerBuild(t *testing.T) {
	f, d, tgt, rec := setup(t)
	valid := map[string]string{"tnt_1.rrc_a": "ogr_a"}
	privateFake(f, valid)
	ctx := context.Background()
	auth := &provider.RegistryAuth{Server: regHost, Username: "tnt_1.rrc_a", Password: "ogr_a", Scope: tenantScope}

	// 没有登记仓库时 snapshot 拉取被拒绝：标记为镜像准备失败。
	err := d.Ensure(ctx, tgt, customReq("ins_01NOA", &provider.RegistryAuth{Server: regHost}))
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"), err.Error())
	assert.Contains(t, err.Error(), "unauthorized")
	assert.Empty(t, f.Registries, "a token-only credential is never registered")

	require.NoError(t, d.Ensure(ctx, tgt, customReq("ins_01CUS", auth)))
	require.Len(t, f.Registries, 1)
	reg := f.Registries[0]
	assert.Equal(t, daytona.RegistryName(tenantScope), reg.Name)
	assert.Equal(t, "opengent-t-tnt1", reg.Name)
	assert.Equal(t, tenantScope, reg.URL, "the entry only matches this tenant's images")
	assert.Equal(t, "tnt_1.rrc_a", reg.Username)
	name, _, _, _ := daytona.SnapshotName(customImage, "eu", ensureReq("x").Resources)
	assert.Equal(t, customImage, rec.last().Image)
	assert.Equal(t, name, rec.last().Name)
	assert.Equal(t, "ready", rec.last().Status)

	// 同一构建、同一凭据：不再登记，也不再构建 snapshot。
	creates := len(f.SnapshotCreates)
	require.NoError(t, d.Ensure(ctx, tgt, customReq("ins_01CUT", auth)))
	assert.Len(t, f.Registries, 1)
	assert.Len(t, f.SnapshotCreates, creates)
	// 另一规格是另一个 snapshot。
	big := customReq("ins_01BIG", auth)
	big.Resources.CPUMillis = 4000
	require.NoError(t, d.Ensure(ctx, tgt, big))
	assert.Len(t, f.SnapshotCreates, creates+1)

	// 登记的凭据不能拉取其他租户的镜像（URL 前缀不匹配，且凭据只授予本租户）。
	assert.False(t, f.PullAuth(otherImage, reg.Username, reg.Password))
	other := customReq("ins_01OTH", auth)
	other.Image = otherImage
	require.Error(t, d.Ensure(ctx, tgt, other))
}

// 机器人凭据轮换（CI2 的 60 天轮换，剩余 30 天时签发新凭据）后，下一次准备以新凭据更新组织中的条目。
func TestCustomImageRegistryFollowsRobotRotation(t *testing.T) {
	f, d, tgt, _ := setup(t)
	valid := map[string]string{"tnt_1.rrc_a": "ogr_a"}
	privateFake(f, valid)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, customReq("ins_01ROA", &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_a", Scope: tenantScope})))

	// 旧凭据过期、新凭据签发；新的构建（另一个 digest）需要重新拉取。
	delete(valid, "tnt_1.rrc_a")
	valid["tnt_1.rrc_b"] = "ogr_b"
	next := customReq("ins_01ROB", &provider.RegistryAuth{Username: "tnt_1.rrc_b", Password: "ogr_b", Scope: tenantScope})
	next.Image = tenantScope + "/tools@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	require.NoError(t, d.Ensure(ctx, tgt, next))
	require.Len(t, f.Registries, 1, "the entry is updated in place")
	assert.Equal(t, "tnt_1.rrc_b", f.Registries[0].Username)
	assert.Equal(t, "ogr_b", f.Registries[0].Password)
	assert.Equal(t, 1, countCalls(f, "PATCH /api/docker-registry/"))
}

func TestCustomImageNeedsTheRegistryPermission(t *testing.T) {
	f, d, tgt, _ := setup(t)
	privateFake(f, map[string]string{"tnt_1.rrc_a": "ogr_a"})
	f.Permissions = slices.DeleteFunc(slices.Clone(f.Permissions), func(p string) bool { return p == daytona.RegistryPermission })
	chk := d.Check(context.Background(), tgt)
	assert.True(t, chk.OK(), chk.Error)
	assert.Contains(t, chk.Warnings, daytona.WarningRegistryPermission)

	err := d.Ensure(context.Background(), tgt, customReq("ins_01PRM", &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_a", Scope: tenantScope}))
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"))
	assert.Contains(t, err.Error(), daytona.RegistryPermission)
	// 标准镜像不受影响。
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_01STD")))
}

// 构建被回收后删除 snapshot；仍有沙箱由它创建时不删除。
func TestRemoveTemplateKeepsSnapshotsInUse(t *testing.T) {
	f, d, tgt, rec := setup(t)
	privateFake(f, map[string]string{"tnt_1.rrc_a": "ogr_a"})
	ctx := context.Background()
	req := customReq("ins_01RMV", &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_a", Scope: tenantScope})
	require.NoError(t, d.Ensure(ctx, tgt, req))
	tpl := rec.last()
	require.ErrorIs(t, d.RemoveTemplate(ctx, tgt, tpl), sandbox.ErrTemplateInUse)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl))
	f.Mu.Lock()
	for _, s := range f.Snapshots {
		assert.NotEqual(t, tpl.Name, s.Name)
	}
	f.Mu.Unlock()
	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl), "an already removed snapshot is fine")
}

func TestCustomImageCapability(t *testing.T) {
	assert.True(t, sandbox.CapabilitiesFor(&daytona.Driver{}, sandbox.Target{Driver: "daytona"}).CustomImage)
}

func countCalls(f *daytonatest.Server, prefix string) int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	n := 0
	for _, c := range f.Calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestSnapshotFailureRedactsCurrentRegistryPassword(t *testing.T) {
	f, d, tgt, rec := setup(t)
	auth := &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "robot-private-password-0001", Scope: tenantScope}
	privateFake(f, map[string]string{auth.Username: auth.Password})
	f.SnapshotFails = "registry rejected " + auth.Password
	err := d.Ensure(context.Background(), tgt, customReq("ins_01ERR", auth))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), auth.Password)
	assert.Contains(t, err.Error(), "[redacted]")
	last := rec.last()
	assert.Equal(t, "failed", last.Status)
	assert.NotContains(t, last.Error, auth.Password)
	assert.Contains(t, last.Error, "[redacted]")
}
