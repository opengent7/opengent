package daytona

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

type registryEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
}

func RegistryName(scope string) string {
	scope = strings.TrimRight(scope, "/")
	return "opengent-" + scope[strings.LastIndex(scope, "/")+1:]
}

func registryFlightKey(t sandbox.Target, auth provider.RegistryAuth) string {
	parts := []string{t.TenantID, t.ID, t.Endpoint, t.APIKey, auth.Server, auth.Scope, auth.Username, auth.Password, auth.Token}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%q:%q:%q", t.ConfigurationRevision, parts, t.Options, t.ExtraOptions)
	return string(h.Sum(nil))
}

func (d *Driver) ensureRegistry(ctx context.Context, t sandbox.Target, auth *provider.RegistryAuth) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if auth == nil || !validRegistryScope(strings.TrimRight(auth.Scope, "/")) {
		return errors.New("daytona: the platform registry credential has no repository scope")
	}
	credential := *auth
	t.Options = maps.Clone(t.Options)
	t.ExtraOptions = maps.Clone(t.ExtraOptions)
	ch := d.registries.DoChan(registryFlightKey(t, credential), func() (any, error) {
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*callTimeout)
		defer cancel()
		err := d.doEnsureRegistry(shared, t, &credential)
		return nil, sandbox.RedactError(err, t.APIKey, credential.Password, credential.Token)
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-ch:
		if err := ctx.Err(); err != nil {
			return err
		}
		return res.Err
	}
}

func validRegistryScope(scope string) bool {
	host, repo, ok := strings.Cut(scope, "/")
	if !ok || host == "" || strings.ContainsAny(host, "@?# ") {
		return false
	}
	for part := range strings.SplitSeq(repo, "/") {
		if !e2bwire.ValidID(part) {
			return false
		}
	}
	return true
}

func registryScope(raw string) string {
	if scheme, rest, ok := strings.Cut(raw, "://"); ok && (scheme == "https" || scheme == "http") {
		raw = rest
	}
	return strings.TrimRight(raw, "/")
}

func (d *Driver) doEnsureRegistry(ctx context.Context, t sandbox.Target, auth *provider.RegistryAuth) error {
	var list []registryEntry
	if err := d.do(ctx, t, http.MethodGet, "/docker-registry", nil, &list); err != nil {
		return registryError("list the organization's registries", err)
	}
	if list == nil {
		return errors.New("daytona: missing registry list")
	}
	name, scope := RegistryName(auth.Scope), strings.TrimRight(auth.Scope, "/")
	body := map[string]any{"name": name, "url": scope, "username": auth.Username, "password": auth.Password}
	// external: A name or URL collision alone does not authorize credential rotation.
	var cur *registryEntry
	for i := range list {
		e := &list[i]
		sameName, sameScope := e.Name == name, registryScope(e.URL) == scope
		if !sameName && !sameScope {
			continue
		}
		if !sameName || !sameScope || cur != nil || !e2bwire.ValidID(e.ID) {
			return errors.New("daytona: ambiguous registry identity")
		}
		cur = e
	}
	if cur == nil {
		if err := d.do(ctx, t, http.MethodPost, "/docker-registry", body, nil); err != nil {
			return registryError("register the platform registry", err)
		}
		return nil
	}
	for i := range list {
		if &list[i] != cur && list[i].ID == cur.ID {
			return errors.New("daytona: duplicate registry ID")
		}
	}
	// external: Daytona omits the password from GET. A robot can rotate it without changing username.
	if err := d.do(ctx, t, http.MethodPatch, "/docker-registry/"+url.PathEscape(cur.ID), body, nil); err != nil {
		return registryError("update the platform registry credential", err)
	}
	return nil
}

func registryError(what string, err error) error {
	// external: Registry failures can echo submitted credentials. Retain only the HTTP status.
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		err = &APIError{Status: apiErr.Status, Message: http.StatusText(apiErr.Status)}
	}
	if statusIs(err, http.StatusForbidden) {
		return fmt.Errorf("daytona: %s: the API key lacks the %s permission required for custom images: %w", what, RegistryPermission, err)
	}
	return fmt.Errorf("daytona: %s: %w", what, err)
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	if !validResourceKey(tpl.ResourceID) || !validResourceKey(tpl.Name) {
		return sandbox.ErrTemplateIdentity
	}
	if tpl.ConfigurationChanged {
		account, err := d.snapshotAccount(ctx, t)
		if err != nil {
			return err
		}
		if account != tpl.ResourceAccount {
			return sandbox.ErrTemplateIdentity
		}
	}
	s, err := d.getSnapshot(ctx, t, tpl.Name, tpl.Image)
	if err != nil {
		return err
	}
	if s == nil {
		if tpl.ConfigurationChanged {
			return sandbox.ErrTemplateIdentity
		}
		return d.confirmSnapshotAbsent(ctx, t, tpl.ResourceID)
	}
	if s.ID != tpl.ResourceID || (tpl.Status == "failed" && !s.failed()) {
		return sandbox.ErrTemplateIdentity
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
	seen := make(map[string]bool)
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
		if res.Items == nil {
			return false, errors.New("daytona: missing snapshot reference list")
		}
		for _, s := range res.Items {
			if (s.Snapshot == "" || s.Snapshot == name) && s.State != stateDestroyed {
				return true, nil
			}
		}
		if res.NextCursor == nil || *res.NextCursor == "" {
			return false, nil
		}
		cursor = *res.NextCursor
		if strings.TrimSpace(cursor) != cursor || seen[cursor] {
			return false, errors.New("daytona: invalid snapshot reference cursor")
		}
		seen[cursor] = true
	}
	return false, errors.New("daytona: snapshot reference page limit reached")
}
