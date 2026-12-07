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

// Daytona 按去协议仓库前缀匹配并隐藏密码，凭据轮换通过用户名变化识别并 PATCH。

type registryEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
}

func RegistryName(scope string) string {
	return "opengent-" + scope[strings.LastIndex(scope, "/")+1:]
}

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
