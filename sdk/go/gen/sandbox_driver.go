package gen

import "regexp"

// The registry may add drivers. Keep the exported enum names for existing callers.
var sandboxDriverKey = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type (
	SandboxDriverDriver              string
	SandboxTargetConfigDriver        string
	SandboxTargetInputDriver         string
	UpdateSandboxTargetRequestDriver string
)

const (
	SandboxDriverDriverCubesandbox SandboxDriverDriver = "cubesandbox"
	SandboxDriverDriverDaytona     SandboxDriverDriver = "daytona"
	SandboxDriverDriverE2b         SandboxDriverDriver = "e2b"
	SandboxDriverDriverOpensandbox SandboxDriverDriver = "opensandbox"
	SandboxDriverDriverSpace       SandboxDriverDriver = "space"
	SandboxDriverDriverVercel      SandboxDriverDriver = "vercel"
)

// Valid checks the key syntax. Availability depends on the server and tenant.
func (key SandboxDriverDriver) Valid() bool { return sandboxDriverKey.MatchString(string(key)) }

const (
	SandboxTargetConfigDriverCubesandbox SandboxTargetConfigDriver = "cubesandbox"
	SandboxTargetConfigDriverDaytona     SandboxTargetConfigDriver = "daytona"
	SandboxTargetConfigDriverE2b         SandboxTargetConfigDriver = "e2b"
	SandboxTargetConfigDriverOpensandbox SandboxTargetConfigDriver = "opensandbox"
	SandboxTargetConfigDriverSpace       SandboxTargetConfigDriver = "space"
	SandboxTargetConfigDriverVercel      SandboxTargetConfigDriver = "vercel"
)

// Valid checks the key syntax. Availability depends on the server and tenant.
func (key SandboxTargetConfigDriver) Valid() bool { return sandboxDriverKey.MatchString(string(key)) }

const (
	SandboxTargetInputDriverCubesandbox SandboxTargetInputDriver = "cubesandbox"
	SandboxTargetInputDriverDaytona     SandboxTargetInputDriver = "daytona"
	SandboxTargetInputDriverE2b         SandboxTargetInputDriver = "e2b"
	SandboxTargetInputDriverOpensandbox SandboxTargetInputDriver = "opensandbox"
	SandboxTargetInputDriverSpace       SandboxTargetInputDriver = "space"
	SandboxTargetInputDriverVercel      SandboxTargetInputDriver = "vercel"
)

// Valid checks the key syntax. Availability depends on the server and tenant.
func (key SandboxTargetInputDriver) Valid() bool { return sandboxDriverKey.MatchString(string(key)) }

const (
	UpdateSandboxTargetRequestDriverCubesandbox UpdateSandboxTargetRequestDriver = "cubesandbox"
	UpdateSandboxTargetRequestDriverDaytona     UpdateSandboxTargetRequestDriver = "daytona"
	UpdateSandboxTargetRequestDriverE2b         UpdateSandboxTargetRequestDriver = "e2b"
	UpdateSandboxTargetRequestDriverOpensandbox UpdateSandboxTargetRequestDriver = "opensandbox"
	UpdateSandboxTargetRequestDriverSpace       UpdateSandboxTargetRequestDriver = "space"
	UpdateSandboxTargetRequestDriverVercel      UpdateSandboxTargetRequestDriver = "vercel"
)

// Valid checks the key syntax. Availability depends on the server and tenant.
func (key UpdateSandboxTargetRequestDriver) Valid() bool {
	return sandboxDriverKey.MatchString(string(key))
}
