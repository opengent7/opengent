package domain

import (
	"slices"
	"time"
)

type SandboxDriverDescriptor struct {
	Driver                   string
	DisplayName              string
	Hostings                 []string
	DefaultEgressModes       []string
	UsesTrafficURL           bool
	SaaSRequiresHTTPS        bool
	PrivateHTTPAllowed       bool
	AllowsClusterEgress      bool
	SupportsTemplates        bool
	SupportsSessionCap       bool
	SupportsSnapshotSettings bool
	SupportsResourceShape    bool
	SupportsEphemeral        bool
	SupportsFork             bool
	SupportsWarmPool         bool
	SupportsExec             bool
	SupportsPortPreview      bool
	DefaultCustomImage       bool
	DefaultMaxRun            time.Duration
	Persistence              string
	Hibernate                string
	UserIsolation            bool
}

var sandboxDriverDescriptors = []SandboxDriverDescriptor{
	{
		Driver:              SandboxDriverOpenSandbox,
		DisplayName:         "OpenSandbox",
		Hostings:            []string{SandboxSelfHosted},
		DefaultEgressModes:  []string{"tunnel", "platform"},
		AllowsClusterEgress: true,
		SupportsPortPreview: true,
		DefaultCustomImage:  true,
		Persistence:         "disk",
		Hibernate:           "stop",
		UserIsolation:       true,
	},
	{
		Driver:              SandboxDriverE2B,
		DisplayName:         "E2B",
		Hostings:            []string{SandboxSelfHosted, SandboxSaaS},
		DefaultEgressModes:  []string{"tunnel", "platform"},
		UsesTrafficURL:      true,
		PrivateHTTPAllowed:  true,
		SupportsTemplates:   true,
		SupportsSessionCap:  true,
		SupportsEphemeral:   true,
		SupportsWarmPool:    true,
		SupportsPortPreview: true,
		DefaultCustomImage:  true,
		Persistence:         "pause",
		Hibernate:           "pause",
		UserIsolation:       true,
	},
	{
		Driver:              SandboxDriverCubeSandbox,
		DisplayName:         "CubeSandbox",
		Hostings:            []string{SandboxSelfHosted},
		DefaultEgressModes:  []string{"tunnel", "platform"},
		UsesTrafficURL:      true,
		PrivateHTTPAllowed:  true,
		SupportsTemplates:   true,
		SupportsSessionCap:  true,
		SupportsEphemeral:   true,
		SupportsWarmPool:    true,
		SupportsPortPreview: true,
		DefaultCustomImage:  true,
		Persistence:         "pause",
		Hibernate:           "pause",
		UserIsolation:       true,
	},
	{
		Driver:              SandboxDriverSpace,
		DisplayName:         "Perplexity SPACE",
		Hostings:            []string{SandboxSelfHosted},
		DefaultEgressModes:  []string{"tunnel", "platform"},
		UsesTrafficURL:      true,
		PrivateHTTPAllowed:  true,
		SupportsTemplates:   true,
		SupportsSessionCap:  true,
		SupportsEphemeral:   true,
		SupportsWarmPool:    true,
		SupportsPortPreview: true,
		DefaultCustomImage:  false,
		Persistence:         "pause",
		Hibernate:           "pause",
		UserIsolation:       true,
	},
	{
		Driver:              SandboxDriverDaytona,
		DisplayName:         "Daytona",
		Hostings:            []string{SandboxSaaS},
		DefaultEgressModes:  []string{"tunnel"},
		SaaSRequiresHTTPS:   true,
		SupportsTemplates:   true,
		SupportsEphemeral:   true,
		SupportsWarmPool:    true,
		SupportsPortPreview: true,
		DefaultCustomImage:  true,
		Persistence:         "disk",
		Hibernate:           "stop",
		UserIsolation:       true,
	},
	{
		Driver:                   SandboxDriverVercel,
		DisplayName:              "Vercel",
		Hostings:                 []string{SandboxSaaS},
		DefaultEgressModes:       []string{"tunnel", "platform"},
		SaaSRequiresHTTPS:        true,
		SupportsTemplates:        true,
		SupportsSnapshotSettings: true,
		SupportsResourceShape:    true,
		SupportsEphemeral:        true,
		SupportsWarmPool:         true,
		SupportsPortPreview:      true,
		DefaultCustomImage:       true,
		DefaultMaxRun:            24 * time.Hour,
		Persistence:              "snapshot",
		Hibernate:                "stop",
		UserIsolation:            true,
	},
}

func cloneSandboxDriverDescriptor(d SandboxDriverDescriptor) SandboxDriverDescriptor {
	d.Hostings = slices.Clone(d.Hostings)
	d.DefaultEgressModes = slices.Clone(d.DefaultEgressModes)
	return d
}

func AllSandboxDriverDescriptors() []SandboxDriverDescriptor {
	out := make([]SandboxDriverDescriptor, len(sandboxDriverDescriptors))
	for i, d := range sandboxDriverDescriptors {
		out[i] = cloneSandboxDriverDescriptor(d)
	}
	return out
}

func LookupSandboxDriverDescriptor(driver string) (SandboxDriverDescriptor, bool) {
	for _, d := range sandboxDriverDescriptors {
		if d.Driver == driver {
			return cloneSandboxDriverDescriptor(d), true
		}
	}
	return SandboxDriverDescriptor{}, false
}
