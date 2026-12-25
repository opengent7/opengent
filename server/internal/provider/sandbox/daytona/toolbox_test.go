package daytona

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func TestToolboxCredentialBoundary(t *testing.T) {
	const custom = "https://control.example:8443/api"
	for _, tc := range []struct {
		name, endpoint, proxy string
		allowed               bool
	}{
		{"cloud proxy", DefaultEndpoint, defaultToolbox, true},
		{"cloud default port", "https://APP.daytona.io:443/api", "https://PROXY.app.daytona.io:443/toolbox/", true},
		{"control origin", DefaultEndpoint, "https://app.daytona.io/toolbox", true},
		{"custom prefix", custom, "https://control.example:8443/internal/toolbox/", true},
		{"http same origin", "http://127.0.0.1:8080/api", "http://127.0.0.1:8080/toolbox", true},
		{"ipv6 same origin", "https://[::1]/api", "https://[::1]:443/toolbox", true},
		{"unrelated https", DefaultEndpoint, "https://another.example/toolbox", false},
		{"lookalike", DefaultEndpoint, "https://proxy.app.daytona.io.example/toolbox", false},
		{"proxy subdomain", DefaultEndpoint, "https://sandbox.proxy.app.daytona.io/toolbox", false},
		{"other daytona host", DefaultEndpoint, "https://preview.daytona.io/toolbox", false},
		{"proxy port", DefaultEndpoint, "https://proxy.app.daytona.io:444/toolbox", false},
		{"proxy other route", DefaultEndpoint, "https://proxy.app.daytona.io/preview", false},
		{"other control port", "https://app.daytona.io:8443/api", defaultToolbox, false},
		{"invalid endpoint", "https://sensitive@control.example/api", defaultToolbox, false},
		{"unknown endpoint", "", defaultToolbox, false},
		{"unexpected cloud fallback", custom, defaultToolbox, false},
		{"other port", custom, "https://control.example/toolbox", false},
		{"other scheme", custom, "http://control.example:8443/toolbox", false},
		{"userinfo", custom, "https://sensitive@control.example:8443/toolbox", false},
		{"query", custom, "https://control.example:8443/toolbox?sensitive", false},
		{"empty query", custom, "https://control.example:8443/toolbox?", false},
		{"empty fragment", custom, "https://control.example:8443/toolbox#", false},
		{"fragment", custom, "https://control.example:8443/toolbox#sensitive", false},
		{"encoded traversal", custom, "https://control.example:8443/%2e%2e/toolbox", false},
		{"invalid", custom, "https://control.example:bad/sensitive", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgt := sandbox.Target{Endpoint: tc.endpoint, APIKey: "fake-key"}
			d := &Driver{}
			base, err := d.toolboxBase(t.Context(), tgt, &sandboxInfo{ID: "box-1", ToolboxProxyURL: tc.proxy})
			if tc.allowed {
				require.NoError(t, err)
				require.True(t, strings.HasSuffix(base, "/toolbox/box-1"))
				return
			}
			require.Error(t, err)
			require.Empty(t, base)
			require.NotContains(t, err.Error(), "sensitive")
		})
	}
}

func TestToolboxRejectsInvalidIDBeforeDiscovery(t *testing.T) {
	d := Driver{HTTP: &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid sandbox ID reached discovery")
		return nil, nil
	})}}
	for _, id := range []string{"", ".", "..", "../box", "box%2Fother", "box?query", "box#fragment"} {
		_, err := d.toolboxBase(t.Context(), sandbox.Target{Endpoint: DefaultEndpoint}, &sandboxInfo{ID: id})
		require.Error(t, err)
	}
}

func TestDeliverTokenRejectsForeignToolboxBeforePOST(t *testing.T) {
	tgt := sandbox.Target{Endpoint: DefaultEndpoint, TenantID: "tenant", APIKey: "fake-key"}
	inst := provider.Instance{ID: "ins_test", TenantID: tgt.TenantID}
	info, err := json.Marshal(sandboxInfo{
		ID: "box-1", Name: SandboxName(inst.ID), State: stateStarted,
		Labels:          map[string]string{LabelTenant: tgt.TenantID, LabelInstance: inst.ID},
		ToolboxProxyURL: "https://another.example/toolbox",
	})
	require.NoError(t, err)
	requests := 0
	d := Driver{HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, DefaultEndpoint+"/sandbox/og-test", r.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(info)))}, nil
	})}}
	require.ErrorContains(t, d.DeliverToken(t.Context(), tgt, inst, "fake-token"), "untrusted toolbox")
	require.Equal(t, 1, requests)
}

func TestToolboxDiscoveryCredentialBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, result string
		allowed                bool
	}{
		{"cloud default", DefaultEndpoint, "", true},
		{"custom cannot fall back to cloud", "https://control.example/api", "", false},
		{"custom proxy", "https://control.example/api", "https://control.example/toolbox", true},
		{"foreign proxy", DefaultEndpoint, "https://another.example/toolbox", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			d := Driver{HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				require.True(t, r.Header.Get("Authorization") == "Bearer fake-key")
				if requests == 1 {
					require.Equal(t, tc.endpoint+"/sandbox/box-1/toolbox-proxy-url", r.URL.String())
					status := http.StatusOK
					if tc.result == "" {
						status = http.StatusNotFound
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"url":"` + tc.result + `"}`))}, nil
				}
				require.Equal(t, cmp.Or(tc.result, defaultToolbox)+"/box-1/process/execute", r.URL.String())
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"exitCode":0}`))}, nil
			})}}
			err := d.exec(t.Context(), sandbox.Target{Endpoint: tc.endpoint, APIKey: "fake-key"}, &sandboxInfo{ID: "box-1"}, "init", nil, nil, nil)
			if tc.allowed {
				require.NoError(t, err)
				require.Equal(t, 2, requests)
			} else {
				require.Error(t, err)
				require.Equal(t, 1, requests)
			}
		})
	}
}

func TestDaytonaRefusesRedirects(t *testing.T) {
	for _, tc := range []struct {
		name, method, location string
		status                 int
	}{
		{"api subdomain", http.MethodGet, "https://preview.app.daytona.io/", http.StatusFound},
		{"downgrade", http.MethodGet, "http://app.daytona.io/", http.StatusMovedPermanently},
		{"toolbox body replay", http.MethodPost, "https://another.example/", http.StatusTemporaryRedirect},
		{"same origin replay", http.MethodPost, "/other", http.StatusPermanentRedirect},
		{"post to get", http.MethodPost, "/other", http.StatusSeeOther},
		{"malformed location", http.MethodPost, "https://invalid:port/sensitive", http.StatusTemporaryRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			client := &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					require.Equal(t, tc.method, r.Method)
					require.True(t, r.Header.Get("Authorization") == "Bearer fake-key")
					if tc.method == http.MethodPost {
						require.Equal(t, defaultToolbox+"/box-1/process/execute", r.URL.String())
					}
					return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {tc.location}}, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}
			d := Driver{HTTP: client, PollInterval: time.Millisecond}
			tgt := sandbox.Target{Endpoint: DefaultEndpoint, APIKey: "fake-key"}
			var err error
			if tc.method == http.MethodGet {
				err = d.do(t.Context(), tgt, tc.method, "/api-keys/current", nil, nil)
			} else {
				err = d.exec(t.Context(), tgt, &sandboxInfo{ID: "box-1", ToolboxProxyURL: defaultToolbox}, "init", map[string]string{tokenEnv: "fake-token"}, nil, nil)
			}
			require.True(t, statusIs(err, tc.status))
			require.NotContains(t, err.Error(), "sensitive")
			require.Equal(t, 1, requests)
			require.Nil(t, client.CheckRedirect)
		})
	}
}
