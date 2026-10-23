package e2b

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const customImage = "registry.opengent.example/opengent/t-tnt1/tools@sha256:1111111111111111111111111111111111111111111111111111111111111111"

func robot() *provider.RegistryAuth {
	return &provider.RegistryAuth{
		Server: "registry.opengent.example", Username: "tnt_1.rrc_a", Password: "ogr_a", Scope: "registry.opengent.example/opengent/t-tnt1",
	}
}

// 自定义镜像（M7-8）：E2B 的模板构建请求带 fromImageRegistry（type registry），每个"构建 × 规格"一个模板；构建被回收后
// 删除模板，仍有沙箱由它创建时不删除。
func TestCustomImageTemplateCarriesRegistryCredentials(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_cus")
	req.Image, req.RegistryAuth = customImage, robot()
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.buildStarts, 1)
	assert.Equal(t, customImage, f.buildStarts[0]["fromImage"])
	assert.Equal(t, map[string]any{"type": "registry", "username": "tnt_1.rrc_a", "password": "ogr_a"}, f.buildStarts[0]["fromImageRegistry"])
	name, _, _ := TemplateName(customImage, req.Resources)
	tpl := rec.recs[len(rec.recs)-1]
	assert.Equal(t, name, tpl.Name)
	assert.Equal(t, customImage, tpl.Image)
	for _, c := range f.created {
		assert.NotContains(t, c, "fromImageRegistry", "credentials only go to the template build")
	}

	// 标准镜像（Runtime）不带凭据。
	require.NoError(t, d.Prepare(ctx, tgt, "registry.example.com/opengent/runtime:1.2.3", req.Resources))
	assert.NotContains(t, f.buildStarts[len(f.buildStarts)-1], "fromImageRegistry")

	// 回收：沙箱仍在（运行或暂停）时不删除。
	require.ErrorIs(t, d.RemoveTemplate(ctx, tgt, tpl), sandbox.ErrTemplateInUse)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl))
	assert.Len(t, f.deleted, 1)
	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl), "an already removed template is fine")
}

func TestCustomImageTemplateFailureIsAnImagePrepareError(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.buildFails = true
	req := ensureReq("ins_bad")
	req.Image, req.RegistryAuth = customImage, robot()
	err := d.Ensure(context.Background(), tgt, req)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"), err.Error())
}

// CubeSandbox 的模板接口用 registryUsername / registryPassword（v0.7.3 起）。
func TestCubeSandboxCustomImageTemplateCarriesRegistryCredentials(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.cube = true
	req := ensureReq("ins_cube")
	req.Image, req.RegistryAuth = customImage, robot()
	require.NoError(t, d.Ensure(context.Background(), tgt, req))
	require.NotNil(t, f.cubeBuild)
	assert.Equal(t, "tnt_1.rrc_a", f.cubeBuild["registryUsername"])
	assert.Equal(t, "ogr_a", f.cubeBuild["registryPassword"])
}

func TestCustomImageCapability(t *testing.T) {
	assert.True(t, sandbox.CapabilitiesFor(&Driver{}, sandbox.Target{Driver: "e2b"}).CustomImage)
}
