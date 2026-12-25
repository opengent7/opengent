package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateSandboxExtraOptionsWithDescriptor(t *testing.T) {
	desc := SandboxDriverDescriptor{
		Driver: "acme-v2",
		OptionSpecs: []SandboxDriverOptionSpec{
			{Key: "workspace", Storage: SandboxOptionStorageExtraOptions, Required: true, Addressing: true, MaxLength: 20},
			{Key: "mode", Storage: SandboxOptionStorageExtraOptions, Format: "text", MaxLength: 10},
			{Key: "lease", Storage: SandboxOptionStorageExtraOptions, Format: "duration", MaxLength: 8},
		},
	}

	if err := ValidateSandboxExtraOptionsWithDescriptor(desc, map[string]string{"workspace": "team-a", "mode": "fast mode", "lease": "90m"}); err != nil {
		t.Fatalf("valid extra options rejected: %v", err)
	}
	for name, opts := range map[string]map[string]string{
		"missing required":   {"mode": "fast"},
		"unknown key":        {"workspace": "team-a", "other": "value"},
		"invalid identifier": {"workspace": "team a"},
		"invalid duration":   {"workspace": "team-a", "lease": "never"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateSandboxExtraOptionsWithDescriptor(desc, opts); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestValidateSandboxOptionsWithDescriptorSeparatesExtraOptions(t *testing.T) {
	desc := SandboxDriverDescriptor{
		Driver: "acme-v2",
		OptionSpecs: []SandboxDriverOptionSpec{
			{Key: "region", Storage: SandboxOptionStorageOptions, MaxLength: 20},
			{Key: "workspace", Storage: SandboxOptionStorageExtraOptions, MaxLength: 20},
		},
	}
	if err := ValidateSandboxOptionsWithDescriptor(desc, map[string]string{"region": "iad1"}); err != nil {
		t.Fatalf("options rejected: %v", err)
	}
	if err := ValidateSandboxOptionsWithDescriptor(desc, map[string]string{"workspace": "team-a"}); err == nil {
		t.Fatal("extra option accepted as addressing option")
	}
}

func TestSandboxOptionDeclarationsAndSchema(t *testing.T) {
	spec := SandboxDriverOptionSpec{Key: "workspace", Storage: SandboxOptionStorageExtraOptions, MaxLength: 64, Addressing: true}
	for _, key := range []string{
		"", "9bad", "Upper", "with-dash", strings.Repeat("x", 49), "team_id", "project_id", "region", "session_cap",
		"api_key", "authtoken", "private_key", "access_token", "password", "credential", "client_secret", "endpoint", "sandbox_url",
		"egress_policy", "platform_entry", "driver", "settings", "headers", "options", "max_concurrency", "data_processor", "configuration_revision",
	} {
		t.Run(key, func(t *testing.T) {
			item := spec
			item.Key = key
			if ValidateSandboxOptionSpecs(SandboxDriverDescriptor{Driver: "acme-v2", OptionSpecs: []SandboxDriverOptionSpec{item}}) == nil {
				t.Error("unsafe option accepted")
			}
		})
	}
	for _, bad := range [][]SandboxDriverOptionSpec{
		{spec, spec},
		{{Key: "zone", Storage: "options", MaxLength: 12}},
		{{Key: "zone", MaxLength: 12}},
		{{Key: "zone", Storage: "extra_options", MaxLength: 101}},
		{{Key: "zone", Storage: "extra_options", Format: "json", MaxLength: 12}},
		{{Key: "zone", Storage: "extra_options", MaxLength: 12, Addressing: true, NonAddressing: true}},
	} {
		if ValidateSandboxOptionSpecs(SandboxDriverDescriptor{Driver: "acme-v2", OptionSpecs: bad}) == nil {
			t.Fatalf("invalid declaration accepted: %+v", bad)
		}
	}
	desc := SandboxDriverDescriptor{Driver: "acme-v2", OptionSpecs: []SandboxDriverOptionSpec{
		{Key: "workspace", Storage: "extra_options", MaxLength: 64},
		{Key: "mode", Storage: "extra_options", MaxLength: 12, NonAddressing: true},
	}}
	specs := desc.ConfigurationSchema().OptionSpecs
	if !specs[0].Addressing || specs[1].Addressing {
		t.Fatal("extra options must default to addressing unless explicitly declared mutable")
	}
	for _, d := range AllSandboxDriverDescriptors() {
		schema := d.ConfigurationSchema()
		expected, _ := sandboxOptionSpecFor(d.Driver)
		if len(schema.OptionSpecs) != len(expected) {
			t.Fatalf("%s schema mismatch", d.Driver)
		}
		for _, o := range schema.OptionSpecs {
			required, ok := expected[o.Key]
			if !ok || o.Required != required || o.Storage != "options" || o.Addressing == (o.Key == SandboxOptionSessionCap) || o.Format == "" || o.Label == "" {
				t.Fatalf("%s invalid wire spec %+v", d.Driver, o)
			}
		}
	}
}

func TestSandboxExtensionHostingAndEgress(t *testing.T) {
	for _, tc := range []struct {
		hosting, endpoint string
		private, cluster  bool
		want              error
	}{
		{SandboxSelfHosted, "https://service.test", false, true, nil},
		{SandboxSelfHosted, "https://service.test", false, false, ErrInvalidEgressPolicy},
		{SandboxSaaS, "https://service.test", false, true, ErrInvalidEgressPolicy},
		{SandboxSelfHosted, "http://10.0.0.1", false, true, ErrSandboxPlainHTTP},
		{SandboxSelfHosted, "http://10.0.0.1", true, true, nil},
		{SandboxSelfHosted, "http://service.test", true, true, ErrSandboxPlainHTTP},
		{SandboxSaaS, "http://10.0.0.1", true, true, ErrSandboxPlainHTTP},
		{SandboxSelfHosted, "http://169.254.169.254", true, true, ErrSandboxEndpointForbidden},
	} {
		desc := SandboxDriverDescriptor{Driver: "acme-v2", Hostings: []string{tc.hosting}, PrivateHTTPAllowed: tc.private, AllowsClusterEgress: tc.cluster}
		target := SandboxTarget{Driver: desc.Driver, Hosting: tc.hosting, Endpoint: tc.endpoint, MaxConcurrency: 1, EgressPolicy: SandboxEgressCluster, Region: "us", DataProcessor: "test", Acknowledged: true}
		if err := target.ValidateWithDescriptor(desc); !errors.Is(err, tc.want) {
			t.Errorf("%+v: got %v", tc, err)
		}
	}
}
