package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

func TestEgressImageUpgradePullsBeforeRemoveAndReconnectsAllNetworks(t *testing.T) {
	var events []string
	writeJSON := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/opengent-egress/json":
			events = append(events, "inspect-container")
			writeJSON(w, http.StatusOK, `{"Id":"old-id","Config":{"Image":"old-image:1","Labels":{"opengent.managed":"true","opengent.egress":"true"}},"State":{"Running":true},"NetworkSettings":{"Networks":{}}}`)
		case r.Method == http.MethodGet && path == "/networks":
			events = append(events, "list-networks")
			writeJSON(w, http.StatusOK, `[
				{"Name":"og-ins_a-net","Id":"net-a","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"}},
				{"Name":"og-ins_b-net","Id":"net-b","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_b","opengent.tenant_id":"tnt_b"}},
				{"Name":"unrelated","Id":"other","Labels":{"opengent.managed":"true"}}
			]`)
		case r.Method == http.MethodGet && path == "/networks/net-a":
			events = append(events, "inspect-net-a")
			writeJSON(w, http.StatusOK, `{"Name":"og-ins_a-net","Id":"net-a","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.215.0.0/28"}]}}`)
		case r.Method == http.MethodGet && path == "/networks/net-b":
			events = append(events, "inspect-net-b")
			writeJSON(w, http.StatusOK, `{"Name":"og-ins_b-net","Id":"net-b","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_b","opengent.tenant_id":"tnt_b"},"IPAM":{"Config":[{"Subnet":"10.215.0.16/28"}]}}`)
		case r.Method == http.MethodGet && path == "/networks/opengent-egress-out":
			events = append(events, "inspect-out-network")
			writeJSON(w, http.StatusOK, `{"Name":"opengent-egress-out","Id":"out","Labels":{"opengent.managed":"true","opengent.egress":"true"}}`)
		case r.Method == http.MethodGet && path == "/images/example.com/opengent-egress:new/json":
			events = append(events, "inspect-new-image")
			writeJSON(w, http.StatusNotFound, `{"message":"No such image"}`)
		case r.Method == http.MethodPost && path == "/images/create":
			events = append(events, "pull-new-image")
			writeJSON(w, http.StatusOK, "{\"status\":\"downloaded\"}\n")
		case r.Method == http.MethodDelete && path == "/containers/opengent-egress":
			events = append(events, "remove-old-container")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && path == "/containers/create":
			events = append(events, "create-new-container")
			writeJSON(w, http.StatusCreated, `{"Id":"new-id","Warnings":[]}`)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/networks/og-ins_") && strings.HasSuffix(path, "/connect"):
			var req struct {
				Container      string `json:"Container"`
				EndpointConfig struct {
					IPAMConfig struct {
						IPv4Address string `json:"IPv4Address"`
					} `json:"IPAMConfig"`
				} `json:"EndpointConfig"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode network connect: %v", err)
			}
			name := strings.TrimSuffix(strings.TrimPrefix(path, "/networks/"), "/connect")
			events = append(events, "connect-"+name+"-"+req.EndpointConfig.IPAMConfig.IPv4Address)
			if req.Container != egressContainer {
				t.Errorf("connected container = %q", req.Container)
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && path == "/containers/opengent-egress/start":
			events = append(events, "start-new-container")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			writeJSON(w, http.StatusNotFound, `{"message":"unexpected request"}`)
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	cli, err := client.New(
		client.WithHTTPClient(srv.Client()),
		client.WithHost("tcp://"+srv.Listener.Addr().String()),
		client.WithAPIVersion("1.52"),
	)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{cli: cli, opts: Options{Egress: &EgressOptions{Image: "example.com/opengent-egress:new", PolicyDir: "/tmp/policies"}}}
	if err := p.ensureEgressContainer(context.Background()); err != nil {
		t.Fatal(err)
	}

	want := "[inspect-container list-networks inspect-net-a inspect-net-b inspect-out-network inspect-new-image pull-new-image " +
		"remove-old-container create-new-container connect-og-ins_a-net-10.215.0.14 connect-og-ins_b-net-10.215.0.30 start-new-container]"
	if got := fmt.Sprint(events); got != want {
		t.Fatalf("Docker operations:\n got %s\nwant %s", got, want)
	}
}

func TestEgressImageUpgradeFailureRequiresNetworkReconciliationRetry(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/opengent-egress/json":
			_, _ = w.Write([]byte(`{"Id":"old-id","Config":{"Image":"old-image:1","Labels":{"opengent.managed":"true","opengent.egress":"true"}},"State":{"Running":true}}`))
		case r.Method == http.MethodGet && path == "/networks":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && path == "/networks/opengent-egress-out":
			_, _ = w.Write([]byte(`{"Name":"opengent-egress-out","Labels":{"opengent.managed":"true","opengent.egress":"true"}}`))
		case r.Method == http.MethodGet && path == "/images/example.com/opengent-egress:new/json":
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodDelete && path == "/containers/opengent-egress":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"remove failed"}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"unexpected request"}`))
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	cli, err := client.New(
		client.WithHTTPClient(srv.Client()),
		client.WithHost("tcp://"+srv.Listener.Addr().String()),
		client.WithAPIVersion("1.52"),
	)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{
		cli:              cli,
		opts:             Options{Egress: &EgressOptions{Image: "example.com/opengent-egress:new", PolicyDir: "/tmp/policies"}},
		egressReconciled: true,
	}
	if err := p.ensureEgressContainer(context.Background()); err == nil {
		t.Fatal("upgrade unexpectedly succeeded")
	}
	if p.egressReconciled {
		t.Fatal("failed upgrade kept stale reconciled state")
	}
}
