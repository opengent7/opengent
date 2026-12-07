package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/provider"
)

func testProvider(t *testing.T, h http.Handler, opts Options) *Provider {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cli, err := client.New(
		client.WithHTTPClient(srv.Client()),
		client.WithHost("tcp://"+srv.Listener.Addr().String()),
		client.WithAPIVersion("1.52"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return &Provider{cli: cli, opts: opts}
}

func TestRoutedEgressRequiresGatewayPriorityAPI(t *testing.T) {
	var created bool
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.47")
		switch {
		case r.Method == http.MethodGet && path == "/networks/og-ins_a-net":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodPost && path == "/networks/create":
			created = true
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	cli, err := client.New(
		client.WithHTTPClient(srv.Client()),
		client.WithHost("tcp://"+srv.Listener.Addr().String()),
		client.WithAPIVersion("1.47"),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	p := &Provider{
		cli: cli,
		opts: Options{
			SubnetPool: netip.MustParsePrefix("10.213.0.0/16"),
			Egress:     &EgressOptions{Routed: true},
		},
	}
	_, err = p.ensureNetwork(context.Background(), "ins_a", "tnt_a")
	if err == nil || !strings.Contains(err.Error(), "Docker API 1.48") {
		t.Fatalf("old Docker API error = %v", err)
	}
	if created {
		t.Fatal("routed network was created before rejecting old Docker API")
	}
	boundaryClient, err := client.New(client.WithAPIVersion("1.48"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = boundaryClient.Close() }()
	boundary := &Provider{cli: boundaryClient, opts: Options{Egress: &EgressOptions{Routed: true}}}
	if err := boundary.requireRoutedGatewayPriority(); err != nil {
		t.Fatalf("Docker API 1.48 rejected: %v", err)
	}
	// The Node Agent checks before installing the host firewall, with an inspector that has no egress options.
	if err := (&Provider{cli: cli}).CheckRoutedEgressSupport(); err == nil || !strings.Contains(err.Error(), "Docker API 1.48") {
		t.Fatalf("inspector check on Docker API 1.47 = %v", err)
	}
	if err := (&Provider{cli: boundaryClient}).CheckRoutedEgressSupport(); err != nil {
		t.Fatalf("inspector check on Docker API 1.48 = %v", err)
	}
}

func TestEgressNetworkingConfigPinsRoutedDefaultGateway(t *testing.T) {
	routed := egressNetworkingConfig(&EgressOptions{Routed: true})
	if endpoint := routed.EndpointsConfig[egressOutNetwork]; endpoint == nil || endpoint.GwPriority != 1 {
		t.Fatalf("routed egress endpoint = %+v", endpoint)
	}
	internal := egressNetworkingConfig(&EgressOptions{})
	if endpoint := internal.EndpointsConfig[egressOutNetwork]; endpoint == nil || endpoint.GwPriority != 0 {
		t.Fatalf("internal egress endpoint = %+v", endpoint)
	}
	tests := []struct {
		name     string
		networks map[string]*network.EndpointSettings
		want     bool
	}{
		{name: "pinned", networks: map[string]*network.EndpointSettings{
			egressOutNetwork: {GwPriority: 1}, "og-ins_a-net": {GwPriority: 0},
		}, want: true},
		{name: "legacy proxy", networks: map[string]*network.EndpointSettings{
			egressOutNetwork: {GwPriority: 0}, "og-ins_a-net": {GwPriority: 0},
		}},
		{name: "competing endpoint", networks: map[string]*network.EndpointSettings{
			egressOutNetwork: {GwPriority: 1}, "unexpected": {GwPriority: 2},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := egressGatewayPriorityReady(tt.networks); got != tt.want {
				t.Fatalf("egressGatewayPriorityReady() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRoutedInstanceUsesNoRestartPolicy(t *testing.T) {
	for _, tt := range []struct {
		name              string
		kernelWithoutIPv6 bool
		wantSysctls       map[string]string
	}{
		{name: "kernel with IPv6", wantSysctls: routedIPv6Sysctls()},
		{name: "kernel without IPv6", kernelWithoutIPv6: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var restart string
			var sysctls map[string]string
			p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.52")
				if r.Method != http.MethodPost || path != "/containers/create" {
					t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var req struct {
					HostConfig struct {
						RestartPolicy struct {
							Name string `json:"Name"`
						} `json:"RestartPolicy"`
						Sysctls map[string]string `json:"Sysctls"`
					} `json:"HostConfig"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				restart = req.HostConfig.RestartPolicy.Name
				sysctls = req.HostConfig.Sysctls
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"Id":"new","Warnings":[]}`))
			}), Options{Egress: &EgressOptions{Routed: true}})
			p.kernelWithoutIPv6 = tt.kernelWithoutIPv6
			if _, err := p.create(context.Background(), Spec{InstanceID: "ins_a", TenantID: "tnt_a", Image: "runtime:test"}, "hash"); err != nil {
				t.Fatal(err)
			}
			if restart != "no" {
				t.Fatalf("restart policy = %q, want no", restart)
			}
			if !maps.Equal(sysctls, tt.wantSysctls) {
				t.Fatalf("routed container sysctls = %v, want %v", sysctls, tt.wantSysctls)
			}
		})
	}
}

func TestKernelWithoutIPv6(t *testing.T) {
	dir := t.TempDir()
	if kernelWithoutIPv6(dir) {
		t.Fatal("existing IPv6 proc directory reported as missing")
	}
	missing := filepath.Join(dir, "missing")
	if got, want := kernelWithoutIPv6(missing), runtime.GOOS == "linux"; got != want {
		t.Fatalf("kernelWithoutIPv6(missing) = %v, want %v on %s", got, want, runtime.GOOS)
	}
}

func TestStartBarrierWrapsOnlyContainerStart(t *testing.T) {
	var events []string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		if r.Method != http.MethodPost || path != "/containers/og-ins_a/start" {
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		events = append(events, "docker-start")
		w.WriteHeader(http.StatusNoContent)
	}), Options{})
	p.SetStartBarrier(func(_ context.Context, start func() error) error {
		events = append(events, "barrier-before")
		err := start()
		events = append(events, "barrier-after")
		return err
	})
	if err := p.Start(context.Background(), "ins_a"); err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(events), "[barrier-before docker-start barrier-after]"; got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
}

func TestManagedBridgeNetworkOptionsDisableIPv6(t *testing.T) {
	opts := managedBridgeNetworkOptions(map[string]string{LabelManaged: "true"})
	if opts.EnableIPv4 == nil || !*opts.EnableIPv4 || opts.EnableIPv6 == nil || *opts.EnableIPv6 {
		t.Fatalf("IP family options = ipv4:%v ipv6:%v", opts.EnableIPv4, opts.EnableIPv6)
	}
	disableBridgeMasquerade(&opts)
	if !bridgeMasqueradeDisabled(opts.Options) {
		t.Fatalf("routed bridge masquerade options = %v", opts.Options)
	}
}

func TestInstanceIPv4Subnet(t *testing.T) {
	tests := []struct {
		name    string
		configs []network.IPAMConfig
		want    netip.Prefix
		ipv6    bool
		wantErr bool
	}{
		{name: "IPv4 only", configs: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.213.0.0/28")}}, want: netip.MustParsePrefix("10.213.0.0/28")},
		{name: "automatic IPv6", configs: []network.IPAMConfig{
			{Subnet: netip.MustParsePrefix("fd07:b51a:cc66:d002::/64")}, {Subnet: netip.MustParsePrefix("10.213.0.0/28")},
		}, want: netip.MustParsePrefix("10.213.0.0/28"), ipv6: true},
		{name: "two IPv4", configs: []network.IPAMConfig{
			{Subnet: netip.MustParsePrefix("10.213.0.0/28")}, {Subnet: netip.MustParsePrefix("10.214.0.0/28")},
		}, wantErr: true},
		{name: "IPv6 only", configs: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("fd07:b51a:cc66:d002::/64")}}, wantErr: true},
		{name: "two IPv6", configs: []network.IPAMConfig{
			{Subnet: netip.MustParsePrefix("10.213.0.0/28")},
			{Subnet: netip.MustParsePrefix("fd07:b51a:cc66:d002::/64")},
			{Subnet: netip.MustParsePrefix("fd07:b51a:cc66:d003::/64")},
		}, wantErr: true},
		{name: "wrong IPv6 size", configs: []network.IPAMConfig{
			{Subnet: netip.MustParsePrefix("10.213.0.0/28")}, {Subnet: netip.MustParsePrefix("fd07:b51a:cc66:d002::/56")},
		}, wantErr: true},
		{name: "wrong IPv4 size", configs: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.213.0.0/24")}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ipv6, err := instanceIPv4Subnet(tt.configs)
			if (err != nil) != tt.wantErr || got != tt.want || ipv6 != tt.ipv6 {
				t.Fatalf("instanceIPv4Subnet() = %s, ipv6=%v, err=%v", got, ipv6, err)
			}
		})
	}
}

func TestEnsureEgressOnRejectsRoutedIPv6(t *testing.T) {
	p := &Provider{opts: Options{Egress: &EgressOptions{Routed: true}}}
	_, err := p.ensureEgressOn(context.Background(), "og-ins_a-net", []network.IPAMConfig{
		{Subnet: netip.MustParsePrefix("10.213.0.0/28")},
		{Subnet: netip.MustParsePrefix("fd07:b51a:cc66:d002::/64")},
	})
	if !errors.Is(err, errRoutedIPv6) {
		t.Fatalf("routed dual-stack ensure error = %v", err)
	}
}

func TestRoutedNetworkMigrationRequiresStoppedInstance(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		if r.Method == http.MethodGet && path == "/containers/og-ins_a/json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Config":{"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"}},"State":{"Running":true}}`))
			return
		}
		t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}), Options{Egress: &EgressOptions{Routed: true}})
	labels := map[string]string{LabelManaged: "true", LabelInstance: "ins_a", LabelTenant: "tnt_a"}
	if _, err := p.ensureNetworkMode(context.Background(), "ins_a", "tnt_a", true, labels, nil); err == nil ||
		!strings.Contains(err.Error(), "must be stopped") {
		t.Fatalf("migration error = %v", err)
	}
	if _, err := p.ensureNetworkMode(context.Background(), "ins_a", "tnt_a", false, labels, nil); err == nil ||
		!strings.Contains(err.Error(), "must be stopped") {
		t.Fatalf("masquerading routed-network migration error = %v", err)
	}
	if migrated, err := p.ensureNetworkMode(context.Background(), "ins_a", "tnt_a", false, labels,
		map[string]string{bridgeMasqueradeOption: "false"}); err != nil || migrated {
		t.Fatalf("safe routed network migration = %v, %v", migrated, err)
	}
}

func TestStopRoutedInstancesOnlyStopsStrictManagedMatches(t *testing.T) {
	var stopped []string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/networks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"Name":"og-ins_route-net","Id":"net-route","Internal":false,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_route","opengent.tenant_id":"tnt_a"}},
				{"Name":"og-ins_internal-net","Id":"net-internal","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_internal","opengent.tenant_id":"tnt_a"}}
			]`))
		case r.Method == http.MethodGet && (path == "/networks/net-route" || path == "/networks/net-internal"):
			internal := strings.HasSuffix(path, "net-internal")
			body := `{"Name":"og-ins_route-net","Internal":false,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_route","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.214.0.0/28"}]}}`
			if internal {
				body = `{"Name":"og-ins_internal-net","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_internal","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.214.0.0/28"}]}}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && path == "/containers/og-ins_route/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Config":{"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_route","opengent.tenant_id":"tnt_a"}},"State":{"Running":true}}`))
		case r.Method == http.MethodPost && path == "/containers/og-ins_route/stop":
			stopped = append(stopped, "ins_route")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{StopGrace: time.Second, Egress: &EgressOptions{Routed: true}})
	count, err := p.StopRoutedInstances(context.Background())
	if err != nil || count != 1 || fmt.Sprint(stopped) != "[ins_route]" {
		t.Fatalf("StopRoutedInstances = %d, %v, stopped=%v", count, err, stopped)
	}
}

func TestStoppedInternalNetworkMigratesWithoutVolumes(t *testing.T) {
	var events []string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/og-ins_a/json":
			events = append(events, "inspect-container")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Config":{"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"}},"State":{"Running":false}}`))
		case r.Method == http.MethodDelete && path == "/containers/og-ins_a":
			events = append(events, "remove-container")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && path == "/networks/og-ins_a-net/disconnect":
			events = append(events, "disconnect-proxy")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && path == "/networks/og-ins_a-net":
			events = append(events, "remove-network")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{Egress: &EgressOptions{Routed: true}})
	labels := map[string]string{LabelManaged: "true", LabelInstance: "ins_a", LabelTenant: "tnt_a"}
	migrated, err := p.ensureNetworkMode(context.Background(), "ins_a", "tnt_a", true, labels, nil)
	if err != nil || !migrated {
		t.Fatalf("migration = %v, %v", migrated, err)
	}
	if got, want := fmt.Sprint(events), "[inspect-container remove-container disconnect-proxy remove-network]"; got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
}

func TestFirewallOffRejectsExistingRoutedNetwork(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/networks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Name":"og-ins_a-net","Id":"net-a","Internal":false,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"}}]`))
		case r.Method == http.MethodGet && path == "/networks/net-a":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Name":"og-ins_a-net","Id":"net-a","Internal":false,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.214.0.0/28"}]}}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{SubnetPool: netip.MustParsePrefix("10.213.0.0/16"), Egress: &EgressOptions{}})
	subnets, err := p.RoutedEgressSubnets(context.Background())
	if err != nil || len(subnets) != 1 || subnets[0] != netip.MustParsePrefix("10.214.0.0/28") {
		t.Fatalf("routed subnets = %v, %v", subnets, err)
	}
	if err := p.ValidateEgressNetworkMode(context.Background()); err == nil {
		t.Fatal("host firewall off accepted a routed instance network")
	}
}

func TestExistingInternalNetworkAllowsAutomaticIPv6IPAM(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/networks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Name":"og-ins_a-net","Id":"net-a","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"}}]`))
		case r.Method == http.MethodGet && path == "/networks/net-a":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Name":"og-ins_a-net","Id":"net-a","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.213.0.0/28"},{"Subnet":"fd07:b51a:cc66:d002::/64"}]}}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{Egress: &EgressOptions{}})
	subnets, err := p.RoutedEgressSubnets(context.Background())
	if err != nil || len(subnets) != 0 {
		t.Fatalf("routed subnets = %v, %v", subnets, err)
	}
	if err := p.ValidateEgressNetworkMode(context.Background()); err != nil {
		t.Fatalf("valid dual-stack internal network rejected: %v", err)
	}
}

func TestExistingRoutedNetworkRejectsIPv6IPAM(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/networks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Name":"og-ins_a-net","Id":"net-a","Internal":false,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"}}]`))
		case r.Method == http.MethodGet && path == "/networks/net-a":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Name":"og-ins_a-net","Id":"net-a","Internal":false,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.214.0.0/28"},{"Subnet":"fd07:b51a:cc66:d002::/64"}]}}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{Egress: &EgressOptions{Routed: true}})
	if _, err := p.RoutedEgressSubnets(context.Background()); err == nil || !strings.Contains(err.Error(), "IPv6 enabled") {
		t.Fatalf("dual-stack routed network error = %v", err)
	}
}

func TestRunningUsageSkipsManagedNonInstanceContainers(t *testing.T) {
	var inspected []string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"Id":"egress","Labels":{"opengent.managed":"true","opengent.egress":"true"}},
				{"Id":"instance","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a"}}
			]`))
		case r.Method == http.MethodGet && path == "/containers/instance/json":
			inspected = append(inspected, "instance")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"HostConfig":{"NanoCpus":500000000,"Memory":1048576}}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})
	cpu, memory, running, err := p.RunningUsage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cpu != 500 || memory != 1048576 || running != 1 || fmt.Sprint(inspected) != "[instance]" {
		t.Fatalf("usage = cpu:%d memory:%d running:%d inspected:%v", cpu, memory, running, inspected)
	}
}

func TestExternalUsageCountsLimitsOfUnmanagedContainers(t *testing.T) {
	var inspected []string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			_, _ = w.Write([]byte(`[
				{"Id":"instance","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a"}},
				{"Id":"db","Labels":{}},
				{"Id":"quota","Labels":{"com.example":"x"}},
				{"Id":"unlimited"},
				{"Id":"gone"}
			]`))
		case r.Method == http.MethodGet && path == "/containers/db/json":
			inspected = append(inspected, "db")
			_, _ = w.Write([]byte(`{"HostConfig":{"NanoCpus":2000000000,"Memory":1073741824}}`))
		case r.Method == http.MethodGet && path == "/containers/quota/json":
			inspected = append(inspected, "quota")
			_, _ = w.Write([]byte(`{"HostConfig":{"CpuQuota":50000,"CpuPeriod":100000,"Memory":536870912}}`))
		case r.Method == http.MethodGet && path == "/containers/unlimited/json":
			inspected = append(inspected, "unlimited")
			_, _ = w.Write([]byte(`{"HostConfig":{}}`))
		case r.Method == http.MethodGet && path == "/containers/gone/json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})
	cpu, memory, err := p.ExternalUsage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cpu != 2500 || memory != 1536<<20 || fmt.Sprint(inspected) != "[db quota unlimited]" {
		t.Fatalf("external = cpu:%d memory:%d inspected:%v", cpu, memory, inspected)
	}
}

// 调度依据已分配量：查询容器失败时必须报错，不能少算后当作成功；列出后已删除的容器跳过。
func TestRunningUsageReportsInspectFailures(t *testing.T) {
	inspectStatus := http.StatusInternalServerError
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Id":"instance","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_a"}}]`))
		case r.Method == http.MethodGet && path == "/containers/instance/json":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(inspectStatus)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})
	if _, _, _, err := p.RunningUsage(context.Background()); err == nil {
		t.Fatal("RunningUsage must fail when a container cannot be inspected")
	}
	inspectStatus = http.StatusNotFound
	if _, _, running, err := p.RunningUsage(context.Background()); err != nil || running != 0 {
		t.Fatalf("RunningUsage after removal = running:%d err:%v", running, err)
	}
}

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

// TestScopedEgressReplacesAnotherDeploymentsProxyAndSkipsItsNetworks: a node with a Scope (an e2e Compose project on
// a host that also ran another deployment) replaces a proxy that reads another policy volume even with the same image,
// labels what it creates with the Scope, and connects the proxy only to its own Scope's instance networks.
func TestScopedEgressReplacesAnotherDeploymentsProxyAndSkipsItsNetworks(t *testing.T) {
	var events []string
	var createdLabels map[string]string
	var createdMount string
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
			// the same image, but the other deployment's proxy: no scope, its own policy volume
			writeJSON(w, http.StatusOK, `{"Id":"old-id","Config":{"Image":"example.com/opengent-egress:1","Labels":{"opengent.managed":"true","opengent.egress":"true"}},`+
				`"Mounts":[{"Type":"volume","Name":"opengent-egress","Destination":"/etc/opengent-egress"}],"State":{"Running":true},"NetworkSettings":{"Networks":{}}}`)
		case r.Method == http.MethodGet && path == "/networks":
			events = append(events, "list-networks")
			writeJSON(w, http.StatusOK, `[
				{"Name":"og-ins_mine-net","Id":"net-mine","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_mine","opengent.tenant_id":"tnt_a","opengent.scope":"opengent-e2e"}},
				{"Name":"og-ins_dev-net","Id":"net-dev","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_dev","opengent.tenant_id":"tnt_b"}},
				{"Name":"og-ins_other-net","Id":"net-other","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_other","opengent.tenant_id":"tnt_c","opengent.scope":"other-e2e"}}
			]`)
		case r.Method == http.MethodGet && path == "/networks/net-mine":
			writeJSON(w, http.StatusOK, `{"Name":"og-ins_mine-net","Id":"net-mine","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_mine",`+
				`"opengent.tenant_id":"tnt_a","opengent.scope":"opengent-e2e"},"IPAM":{"Config":[{"Subnet":"10.215.0.0/28"}]}}`)
		case r.Method == http.MethodGet && path == "/networks/net-dev":
			writeJSON(w, http.StatusOK, `{"Name":"og-ins_dev-net","Id":"net-dev","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_dev",`+
				`"opengent.tenant_id":"tnt_b"},"IPAM":{"Config":[{"Subnet":"10.215.0.16/28"}]}}`)
		case r.Method == http.MethodGet && path == "/networks/net-other":
			writeJSON(w, http.StatusOK, `{"Name":"og-ins_other-net","Id":"net-other","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_other",`+
				`"opengent.tenant_id":"tnt_c","opengent.scope":"other-e2e"},"IPAM":{"Config":[{"Subnet":"10.215.0.32/28"}]}}`)
		case r.Method == http.MethodGet && path == "/networks/opengent-egress-out":
			writeJSON(w, http.StatusOK, `{"Name":"opengent-egress-out","Id":"out","Labels":{"opengent.managed":"true","opengent.egress":"true"}}`)
		case r.Method == http.MethodGet && path == "/images/example.com/opengent-egress:1/json":
			writeJSON(w, http.StatusOK, `{}`)
		case r.Method == http.MethodDelete && path == "/containers/opengent-egress":
			events = append(events, "remove-old-container")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && path == "/containers/create":
			var req struct {
				Labels     map[string]string `json:"Labels"`
				HostConfig struct {
					Mounts []struct {
						Source string `json:"Source"`
					} `json:"Mounts"`
				} `json:"HostConfig"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			createdLabels = req.Labels
			if len(req.HostConfig.Mounts) == 1 {
				createdMount = req.HostConfig.Mounts[0].Source
			}
			events = append(events, "create-new-container")
			writeJSON(w, http.StatusCreated, `{"Id":"new-id","Warnings":[]}`)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/networks/og-ins_") && strings.HasSuffix(path, "/connect"):
			events = append(events, "connect-"+strings.TrimSuffix(strings.TrimPrefix(path, "/networks/"), "/connect"))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && path == "/containers/opengent-egress/start":
			events = append(events, "start-new-container")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			writeJSON(w, http.StatusNotFound, `{"message":"unexpected request"}`)
		}
	})
	p := testProvider(t, h, Options{Scope: "opengent-e2e", Egress: &EgressOptions{
		Image: "example.com/opengent-egress:1", PolicyDir: "/var/lib/opengent-egress", PolicyVolume: "opengent-e2e-egress",
	}})
	if err := p.ensureEgressContainer(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "[inspect-container list-networks remove-old-container create-new-container connect-og-ins_mine-net start-new-container]"
	if got := fmt.Sprint(events); got != want {
		t.Fatalf("Docker operations:\n got %s\nwant %s", got, want)
	}
	if createdLabels[LabelScope] != "opengent-e2e" || createdMount != "opengent-e2e-egress" {
		t.Fatalf("new proxy labels %v, policy mount %q", createdLabels, createdMount)
	}
}

func TestEgressContainerCurrent(t *testing.T) {
	inspect := func(labels map[string]string, mounts ...container.MountPoint) container.InspectResponse {
		return container.InspectResponse{Config: &container.Config{Labels: labels}, Mounts: mounts}
	}
	vol := func(name string) container.MountPoint {
		return container.MountPoint{Type: mount.TypeVolume, Name: name, Destination: egressPolicyTarget}
	}
	bind := container.MountPoint{Type: mount.TypeBind, Source: "/var/lib/opengent-egress", Destination: egressPolicyTarget}
	unscoped := map[string]string{LabelManaged: "true", LabelEgress: "true"}
	scoped := map[string]string{LabelManaged: "true", LabelEgress: "true", LabelScope: "opengent-e2e"}
	for _, c := range []struct {
		name   string
		opts   Options
		insp   container.InspectResponse
		expect bool
	}{
		{"unscoped volume", Options{Egress: &EgressOptions{PolicyVolume: "opengent-egress"}}, inspect(unscoped, vol("opengent-egress")), true},
		{"unscoped bind", Options{Egress: &EgressOptions{PolicyDir: "/var/lib/opengent-egress"}}, inspect(unscoped, bind), true},
		{"another volume", Options{Egress: &EgressOptions{PolicyVolume: "opengent-e2e-egress"}}, inspect(unscoped, vol("opengent-egress")), false},
		{"scoped proxy for an unscoped node", Options{Egress: &EgressOptions{PolicyVolume: "opengent-egress"}}, inspect(scoped, vol("opengent-egress")), false},
		{"unscoped proxy for a scoped node", Options{Scope: "opengent-e2e", Egress: &EgressOptions{PolicyVolume: "opengent-egress"}}, inspect(unscoped, vol("opengent-egress")), false},
		{"scoped", Options{Scope: "opengent-e2e", Egress: &EgressOptions{PolicyVolume: "opengent-e2e-egress"}}, inspect(scoped, vol("opengent-e2e-egress")), true},
		{"no policy mount", Options{Egress: &EgressOptions{PolicyVolume: "opengent-egress"}}, inspect(unscoped), false},
		{"created mount config wins", Options{Egress: &EgressOptions{PolicyDir: "/var/lib/opengent-egress"}}, container.InspectResponse{
			Config:     &container.Config{Labels: unscoped},
			HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeBind, Source: "/var/lib/opengent-egress", Target: egressPolicyTarget}}},
			// a runtime path the daemon reports differently (e.g. through a VM share) doesn't make it stale
			Mounts: []container.MountPoint{{Type: mount.TypeBind, Source: "/host_mnt/var/lib/opengent-egress", Destination: egressPolicyTarget}},
		}, true},
		{"created with another volume", Options{Egress: &EgressOptions{PolicyVolume: "opengent-e2e-egress"}}, container.InspectResponse{
			Config:     &container.Config{Labels: unscoped},
			HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: "opengent-egress", Target: egressPolicyTarget}}},
		}, false},
	} {
		p := &Provider{opts: c.opts}
		if got := p.egressContainerCurrent(c.insp); got != c.expect {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestScopedListAndUsageSkipOtherScopes(t *testing.T) {
	var inspected []string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"Id":"mine","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_mine","opengent.scope":"opengent-e2e"}},
				{"Id":"dev","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_dev"}}
			]`))
		case r.Method == http.MethodGet && path == "/containers/mine/json":
			inspected = append(inspected, "mine")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"HostConfig":{"NanoCpus":500000000,"Memory":1048576}}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{Scope: "opengent-e2e"})
	list, err := p.List(context.Background())
	if err != nil || len(list) != 1 || list[0].InstanceID != "ins_mine" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if _, _, running, err := p.RunningUsage(context.Background()); err != nil || running != 1 || fmt.Sprint(inspected) != "[mine]" {
		t.Fatalf("RunningUsage running=%d inspected=%v err=%v", running, inspected, err)
	}
}

// TestListAndStatusOfDoNotTreatPausedOrRestartingAsStopped 覆盖 v35 P1-2：
// Docker 的 paused 与 restarting 均非停机终态，List 与 statusOf 绝不可将其映射为 StateStopped，
// 防止 Node Agent 在对账时误将未决 Stop 提前升级为 ok:true。
func TestListAndStatusOfDoNotTreatPausedOrRestartingAsStopped(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		if r.Method == http.MethodGet && path == "/containers/json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"Id":"c1","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_running"}},
				{"Id":"c2","State":"paused","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_paused"}},
				{"Id":"c3","State":"restarting","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_restarting"}},
				{"Id":"c4","State":"exited","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_exited"}},
				{"Id":"c5","State":"dead","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_dead"}}
			]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}), Options{})
	list, err := p.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := map[string]Status{}
	for _, s := range list {
		got[s.InstanceID] = s
	}
	for id, wantState := range map[string]string{
		"ins_running":    StateRunning,
		"ins_paused":     StateRunning,
		"ins_restarting": StateRunning,
		"ins_exited":     StateStopped,
		"ins_dead":       StateStopped,
	} {
		if got[id].State != wantState {
			t.Fatalf("List[%s] = %+v, want State=%q", id, got[id], wantState)
		}
	}
	if st := statusOf("ins_paused", &container.State{Status: container.StatePaused, Paused: true}); st.State != StateRunning {
		t.Fatalf("statusOf(paused) = %+v, want State=%q", st, StateRunning)
	}
	if st := statusOf("ins_restarting", &container.State{Status: container.StateRestarting, Restarting: true}); st.State != StateRunning {
		t.Fatalf("statusOf(restarting) = %+v, want State=%q", st, StateRunning)
	}
	if st := statusOf("ins_exited", &container.State{Status: container.StateExited}); st.State != StateStopped {
		t.Fatalf("statusOf(exited) = %+v, want State=%q", st, StateStopped)
	}
}

// TestEnsureWithIDAndStopContainerByImmutableID 覆盖 v36 P1-2：
//  1. EnsureWithID 直接返回 ContainerCreate 产出的不可变 Container.ID，且启动按该 ID 执行；
//  2. StopContainer 按不可变 Container.ID 调用 /containers/{id}/stop（而非可变容器名 og-<inst>）；
//  3. 若原容器 ID 返回 404 但同名容器已被新 ID 替换，StopContainer 返回 provider.ErrStaleStop，绝不把旧停止误报成功或停止替换容器。
func TestEnsureWithIDAndStopContainerByImmutableID(t *testing.T) {
	var stopPaths []string
	var currentID string
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/networks/og-tnt_1":
			_, _ = w.Write([]byte(`{"Id":"net1","Name":"og-tnt_1","Internal":false}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/volumes/"):
			_, _ = w.Write([]byte(`{"Name":"vol"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/"):
			_, _ = w.Write([]byte(`{"Id":"img1"}`))
		case r.Method == http.MethodGet && path == "/containers/og-ins_imm/json":
			if currentID == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"no such container"}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":{"opengent.spec_hash":"other"}},"State":{"Status":"running","Running":true}}`, currentID)
		case r.Method == http.MethodPost && path == "/containers/create":
			currentID = "ctr-immutable-b"
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"ctr-immutable-b"}`))
		case r.Method == http.MethodPost && path == "/containers/ctr-immutable-b/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/stop"):
			stopPaths = append(stopPaths, path)
			if path == "/containers/"+currentID+"/stop" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{StopGrace: 5 * time.Second})

	cid, err := p.EnsureWithID(context.Background(), Spec{
		InstanceID: "ins_imm", TenantID: "tnt_1", Image: "img:1",
	})
	if err != nil || cid != "ctr-immutable-b" {
		t.Fatalf("EnsureWithID = (%q, %v), want (ctr-immutable-b, nil)", cid, err)
	}
	if err := p.StopContainer(context.Background(), "ins_imm", cid, 5*time.Second); err != nil {
		t.Fatalf("StopContainer(ctr-immutable-b): %v", err)
	}
	if len(stopPaths) != 1 || stopPaths[0] != "/containers/ctr-immutable-b/stop" {
		t.Fatalf("stopPaths = %v, want [/containers/ctr-immutable-b/stop]", stopPaths)
	}
	// 同名容器被替换为 ctr-immutable-c 后，按旧 ID 停止必须返回 ErrStaleStop 且绝不触碰 ctr-immutable-c！
	currentID = "ctr-immutable-c"
	if err := p.StopContainer(context.Background(), "ins_imm", cid, 5*time.Second); !errors.Is(err, provider.ErrStaleStop) {
		t.Fatalf("StopContainer(old id after replacement) = %v, want ErrStaleStop", err)
	}
	if len(stopPaths) != 2 || stopPaths[1] != "/containers/ctr-immutable-b/stop" {
		t.Fatalf("second StopContainer must target old immutable ID only, got %v", stopPaths)
	}
}
