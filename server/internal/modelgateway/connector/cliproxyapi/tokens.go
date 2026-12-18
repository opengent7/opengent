package cliproxyapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

const APIKeysPath = "/v8/management/config/access/api-keys" //nolint:gosec // G101: an endpoint path, not a credential

const etagAttempts = 3

var errEmptyKeyList = errors.New("refusing to write an empty access.api-keys list")

var errETagDrift = errors.New("the CLIProxyAPI configuration kept changing (412)")

func apiKeys(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) ([]string, string, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: APIKeysPath, Header: connector.BearerHeader(t.Credential)})
	var me *modelgateway.Error
	if errors.As(err, &me) && me.StatusCode == http.StatusNotFound {
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	var keys []string
	etag := res.Header.Get("ETag")
	if json.Unmarshal(res.Body, &keys) != nil || len(etag) < 3 || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		return nil, "", "", modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return keys, etag, res.Header.Get(VersionHeader), nil
}

func putAPIKeys(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, keys []string, etag string) error {
	if len(keys) == 0 {
		return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, 0, errEmptyKeyList)
	}
	body, err := json.Marshal(keys)
	if err != nil {
		return modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	h := connector.BearerHeader(t.Credential)
	h.Set("If-Match", etag)
	_, err = c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodPut, Path: APIKeysPath, Header: h, Body: body})
	return err
}

func preconditionFailed(err error) bool {
	var me *modelgateway.Error
	return errors.As(err, &me) && me.StatusCode == http.StatusPreconditionFailed
}

func currentToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (modelgateway.BackendTokenRef, error) {
	keys, _, version, err := apiKeys(ctx, c, t)
	if err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	want := strings.TrimSpace(current.Value)
	for _, k := range keys {
		if strings.TrimSpace(k) == want {
			return modelgateway.BackendTokenRef{KeyHash: modelgateway.ManagedKeyHash(t.KeySalt, want)}, nil
		}
	}
	return modelgateway.BackendTokenRef{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenNotFound)
}

const keyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

func newClientKey() (string, error) {
	var b strings.Builder
	b.WriteString("sk-og-")
	limit := big.NewInt(int64(len(keyAlphabet)))
	for range 48 {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		b.WriteByte(keyAlphabet[n.Int64()])
	}
	return b.String(), nil
}

func issueToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, name string, _ modelgateway.BackendTokenRef, record func(modelgateway.BackendTokenRef) error) (modelgateway.BackendTokenRef, modelgateway.Credential, error) {
	key, err := newClientKey()
	if err != nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	ref := modelgateway.BackendTokenRef{KeyHash: modelgateway.ManagedKeyHash(t.KeySalt, key), Name: name}
	if err := record(ref); err != nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, err
	}
	for range etagAttempts {
		keys, etag, version, err := apiKeys(ctx, c, t)
		if err != nil {
			return ref, modelgateway.Credential{}, err
		}
		if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
			return ref, modelgateway.Credential{}, err
		}
		if etag == "" {
			return ref, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, modelgateway.ErrBackendTokenNotFound)
		}
		err = putAPIKeys(ctx, c, t, append(keys, key), etag)
		switch {
		case err == nil:
			return ref, modelgateway.Credential{Value: key}, nil
		case !preconditionFailed(err):
			return ref, modelgateway.Credential{}, err
		}
	}
	return ref, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorBackendPrecondition, http.StatusPreconditionFailed, errETagDrift)
}

func revokeToken(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error {
	if ref.KeyHash == "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	for range etagAttempts {
		keys, etag, version, err := apiKeys(ctx, c, t)
		if err != nil {
			return err
		}
		if err := connector.WriteAllowed(version, []string{BackendVersion}); err != nil {
			return err
		}
		kept := make([]string, 0, len(keys))
		for _, k := range keys {
			if modelgateway.ManagedKeyHash(t.KeySalt, strings.TrimSpace(k)) != ref.KeyHash {
				kept = append(kept, k)
			}
		}
		if len(kept) == len(keys) {
			return nil
		}
		err = putAPIKeys(ctx, c, t, kept, etag)
		switch {
		case err == nil:
			return nil
		case !preconditionFailed(err):
			return err
		}
	}
	return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, http.StatusPreconditionFailed, errETagDrift)
}
