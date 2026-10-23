package daytona

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// 自定义镜像（M7-8，plan-m7-sandbox-drivers.md 第六节）：Daytona 构建 snapshot 时按镜像名前缀匹配组织中登记的镜像仓库
// （`POST /docker-registry`，开源实现 docker-registry.service.ts findRegistryByUrlMatch：仓库 URL 去掉协议后是镜像名的前缀，
// 且后接 `/`、`:` 或结尾），用其用户名与密码拉取。驱动把平台仓库登记为 URL = 该租户仓库前缀
// `<仓库地址>/<namespace>/t-<租户>`（provider.RegistryAuth.Scope）、凭据为按"目标 × 租户"签发的机器人凭据：条目只匹配该租户
// 的镜像，凭据本身也只能换取该租户仓库（与平台目录）的拉取令牌。机器人凭据由 CI2 每 60 天签发新的一份（剩余 30 天时），
// 每次为自定义镜像准备 snapshot 时核对条目的 URL 与用户名，不同（轮换后）即以新凭据更新（PATCH）；Daytona 不返回密码，
// 同一用户名视为同一凭据。

// registryEntry 是 Daytona 的镜像仓库条目（只取用到的字段；应答不含密码）。
type registryEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
}

// RegistryName 是平台仓库在组织中的条目名（按租户：组织属于租户的 Daytona 账号，同一组织可能被同一租户的多个目标使用）。
func RegistryName(scope string) string {
	return "opengent-" + scope[strings.LastIndex(scope, "/")+1:]
}

// ensureRegistry 确保组织中有平台仓库（该租户前缀）的条目且用户名为当前的机器人凭据；同一目标的并发调用合并为一次。
func (d *Driver) ensureRegistry(ctx context.Context, t sandbox.Target, auth *provider.RegistryAuth) error {
	if auth.Scope == "" || !strings.Contains(auth.Scope, "/") {
		return errors.New("daytona: the platform registry credential has no repository scope")
	}
	ch := d.registries.DoChan(t.ID+"|"+auth.Scope+"|"+auth.Username, func() (any, error) {
		return nil, d.doEnsureRegistry(ctx, t, auth)
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-ch:
		return res.Err
	}
}

func (d *Driver) doEnsureRegistry(ctx context.Context, t sandbox.Target, auth *provider.RegistryAuth) error {
	var list []registryEntry
	if err := d.do(ctx, t, http.MethodGet, "/docker-registry", nil, &list); err != nil {
		return registryError("list the organization's registries", err)
	}
	name, scope := RegistryName(auth.Scope), strings.TrimRight(auth.Scope, "/")
	body := map[string]any{"name": name, "url": scope, "username": auth.Username, "password": auth.Password}
	var cur *registryEntry
	for i := range list {
		e := &list[i]
		if e.Name == name || strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(e.URL, "https://"), "http://"), "/") == scope {
			if cur == nil || e.Name == name {
				cur = e
			}
		}
	}
	if cur == nil {
		if err := d.do(ctx, t, http.MethodPost, "/docker-registry", body, nil); err != nil {
			return registryError("register the platform registry", err)
		}
		return nil
	}
	if cur.Name == name && cur.Username == auth.Username && strings.TrimRight(cur.URL, "/") == scope {
		return nil
	}
	if err := d.do(ctx, t, http.MethodPatch, "/docker-registry/"+url.PathEscape(cur.ID), body, nil); err != nil {
		return registryError("update the platform registry credential", err)
	}
	return nil
}

func registryError(what string, err error) error {
	if statusIs(err, http.StatusForbidden) {
		return fmt.Errorf("daytona: %s: the API key lacks the %s permission required for custom images: %w", what, RegistryPermission, err)
	}
	return fmt.Errorf("daytona: %s: %w", what, err)
}

// RemoveTemplate 实现 sandbox.TemplateRemover（M7-8）：自定义镜像的构建被回收后删除它的 snapshot。仍有沙箱由该 snapshot
// 创建时不删除（ErrTemplateInUse）：由旧构建创建、尚未重建的实例仍可能依赖它（停止 7 天后的归档与取回）。
func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	s, err := d.getSnapshot(ctx, t, tpl.Name)
	if err != nil || s == nil {
		return err
	}
	inUse, err := d.snapshotInUse(ctx, t, tpl.Name)
	if err != nil {
		return err
	}
	if inUse {
		return sandbox.ErrTemplateInUse
	}
	return d.removeSnapshot(ctx, t, s)
}

// snapshotInUse 报告组织中是否有（未销毁的）沙箱由该 snapshot 创建（GET /sandbox 按 snapshots 筛选，游标分页）。
func (d *Driver) snapshotInUse(ctx context.Context, t sandbox.Target, name string) (bool, error) {
	cursor := ""
	for range 100 {
		q := url.Values{"snapshots": {name}, "limit": {"100"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Items      []sandboxInfo `json:"items"`
			NextCursor *string       `json:"nextCursor"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/sandbox?"+q.Encode(), nil, &res); err != nil {
			return false, err
		}
		for _, s := range res.Items {
			if (s.Snapshot == "" || s.Snapshot == name) && s.State != stateDestroyed {
				return true, nil
			}
		}
		if res.NextCursor == nil || *res.NextCursor == "" || *res.NextCursor == cursor {
			return false, nil
		}
		cursor = *res.NextCursor
	}
	return true, nil
}
