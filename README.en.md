# OpenGent

[简体中文](README.md) | English

OpenGent is a multi-tenant control platform for remote coding agents. It keeps each member's coding-agent instance running long-term on a managed execution target and gives them a persistent session through a web or desktop client. Administrators manage tenants, projects, machines, agent runtimes, model providers and the instance lifecycle in one place.

> The project is under active development: before 1.0, minor versions may include breaking changes. What each capability currently covers, and its limits, is described under "当前范围与限制" (current scope and limits) in [`docs/runtime/arch-platform.md`](docs/runtime/arch-platform.md).
>
> Most design and runtime documentation is currently written in Chinese.

## Features

- **Multi-tenancy and project isolation**: platform → tenant → project → instance. Instances are private to their owner by default.
- **Persistent instances**: the workspace, configuration and recoverable state live on the instance's persistent volume, so agent processes can be stopped and resumed.
- **Unified access**: the Gateway serves as the API entry point, proxies instance domains, issues one-time tickets and controls tunnel access.
- **Execution target abstraction**: Docker, SSH hosts, Kubernetes / K3s (through an Operator or direct API access) and sandbox platforms (OpenSandbox, E2B, CubeSandbox, SPACE, Daytona, Vercel Sandbox) implement one Provider interface and pass the same conformance tests.
- **Model gateway**: real model-provider keys never leave the platform side. Instances reach models through credential substitution (`/p/`) or the model gateway (`/m/`).
- **Runtime management**: the instance image ships the T3 Runtime, the Runtime Agent, `og-init`, and preinstalled core CLIs (Claude Code, Codex, OpenCode, Pi, Antigravity), backed by declarative `ManagedPolicy` controls and digest-verified `og-init` fallback installs.
- **Security boundaries**: PostgreSQL RLS tenant isolation, owner-private instances, envelope-encrypted secrets, append-only audit logs, mTLS node tunnels, an instance egress proxy and sandbox constraints.
- **Clients and SDKs**: Admin Web, plus member web and desktop clients based on T3 Code. Go, Python and TypeScript SDKs are generated from OpenAPI.

## Screenshots

The Admin Web overview page (all screenshots use sample data):

![Admin Web overview](.github/assets/admin-web-dashboard.en-US.png)

| Instances (dark mode) | Usage |
| --- | --- |
| ![Admin Web instance list](.github/assets/admin-web-instances.en-US.png) | ![Admin Web usage page](.github/assets/admin-web-usage.en-US.png) |

## Architecture

```text
Web / Desktop Client
          │
          ▼
       Gateway ─────────── Tunnel Hub ─────────── Node Agent ─── Instance
          │                                (Docker / SSH host)
          │
          ├──────────────── K8s / K3s Operator ─── Instance
          ├──────────────── Sandbox drivers ────── Instance
          ▼
      Control Plane ───────── PostgreSQL
```

Main components in the repository:

| Component | Path | Role |
| --- | --- | --- |
| Control Plane | `server/cmd/server` | API, authentication and authorization, tenants / projects / instances, lifecycle and node registration |
| Gateway / Tunnel Hub | `server/cmd/gateway` | Unified entry point, instance proxy, platform-to-node tunnels |
| Node Agent | `server/cmd/node` | Creates and manages instances on Docker hosts or SSH hosts (systemd) |
| Operator | `server/cmd/operator` | Reconciler for Kubernetes / K3s targets (mode B; in mode A the control plane talks to the API directly) |
| Runtime Agent | `server/cmd/runtime-agent` | In-instance port forwarding, configuration delivery and runtime control |
| `og-init` | `server/cmd/og-init` | Minimal in-instance init process that starts the runtime and signs pairing credentials |
| Egress proxy | `server/cmd/egress` | Instance egress proxy with DNS filtering and SNI / Host matching |
| Public relay | `server/cmd/relay` | Relay that lets sandbox-platform instances reach the platform over the public internet |
| `ogctl` | `server/cmd/ogctl` | CLI for logging in, calling the API and running end-to-end checks |
| Admin Web | `admin-web/` | Console for super administrators and tenant administrators |
| SDK | `sdk/{go,python,typescript}` | Clients and wrappers generated from `server/api/openapi.yaml` |
| T3 Code mirror | `t3code/` | Private mirror submodule for the member client and instance runtime |

## Quick start

### Prerequisites

- Docker 28+ (Engine API 1.48+) with Compose v2. The default routed egress mode needs a default gateway that points at a fixed proxy.
- The Go version is set by the `toolchain` line in [`server/go.mod`](server/go.mod); `GOTOOLCHAIN=auto` downloads it automatically.
- On macOS, OrbStack or Docker Desktop works. The full integration tests and end-to-end flows require Docker.

### Start a single-host environment

```bash
cp deploy/compose/.env.example deploy/compose/.env
# Edit deploy/compose/.env and set at least OPENGENT_AUTH__SIGNING_KEY, OPENGENT_SECRETS__MASTER_KEY and the database password
make dev
make admin-password
```

`make dev` starts PostgreSQL, Mailpit, a local image registry, the control plane and the Gateway. The default entry point is <http://localhost:8080>, which redirects to Admin Web (`/admin/`). You can also use the platform API or `ogctl`.

Register this machine as a Docker execution target:

```bash
install -m 600 /dev/null /secure/path/node.token
printf '%s' '<TOKEN>' > /secure/path/node.token
make node-up TOKEN_FILE=/secure/path/node.token ARGS='--enroll 127.0.0.1:8443 --hub 127.0.0.1:8444 --server-name localhost --ca-fingerprint <HEX>'
rm /secure/path/node.token
```

For the full first-run setup, runtime images, instance access and end-to-end flows, see [`docs/runtime/ops-deploy-compose.md`](docs/runtime/ops-deploy-compose.md).

## Common commands

`make help` lists every target.

| Command | Purpose |
| --- | --- |
| `make gen` | Generate OpenAPI, sqlc, protobuf, K8s CRD and SDK code |
| `make build` | Build all Go components into `bin/` |
| `make test` | Run unit tests (Go and Admin Web) |
| `make test-int` | Run integration tests with testcontainers |
| `make test-race` | Run the Go unit tests with the race detector |
| `make fuzz` | Run every Go fuzz test briefly (`FUZZTIME` sets the time per target) |
| `make vuln` | Check Go dependencies for reachable known vulnerabilities with govulncheck |
| `make e2e-m1b` | Run the Compose end-to-end flow (includes the M1a flow and an Admin Web walkthrough) |
| `make e2e` | Run the Admin Web Playwright tests |
| `make lint` | Run golangci-lint and the Admin Web checks |
| `make runtime-image` | Build the instance runtime image |
| `make runtime-image-multiarch` | Build amd64 + arm64 runtime images; `PUSH=1` pushes the multi-arch index |
| `make down` | Stop the single-host deployment and keep the data volumes |

For the local toolchain and test boundaries, see [`docs/runtime/dev-local-dev.md`](docs/runtime/dev-local-dev.md). For Go server layering and generated directories, see [`server/README.md`](server/README.md).

## Documentation

- [`docs/README.md`](docs/README.md): documentation index and conventions
- [`docs/design/prd-opengent.md`](docs/design/prd-opengent.md): current product requirements baseline
- [`docs/runtime/arch-platform.md`](docs/runtime/arch-platform.md): implemented platform components and communication paths
- [`server/internal/config/REFERENCE.md`](server/internal/config/REFERENCE.md): configuration keys, environment variables and defaults for every component (generated from code)
- [`docs/runtime/spec-instance-state-machine.md`](docs/runtime/spec-instance-state-machine.md): instance state machine and asynchronous operations
- [`docs/runtime/spec-access-control.md`](docs/runtime/spec-access-control.md): roles, tenant isolation and owner-private rules
- [`docs/runtime/spec-opt-in-switches.md`](docs/runtime/spec-opt-in-switches.md): D-129 / D-131 / D-134 platform and tenant opt-in switch matrix and two-tier privacy boundaries
- [`docs/runtime/guide-admin-tenant.md`](docs/runtime/guide-admin-tenant.md), [`docs/runtime/guide-admin-platform.md`](docs/runtime/guide-admin-platform.md): Admin Web guides

The API contract is [`server/api/openapi.yaml`](server/api/openapi.yaml), and the tunnel protocol is defined in [`server/proto/`](server/proto/). `docs/README.md` explains how design-time and runtime documents are split.

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md) for the contribution workflow and [`AGENTS.md`](AGENTS.md) for engineering conventions. Report security issues privately as described in [`SECURITY.md`](SECURITY.md). Everyone taking part is expected to follow the [Code of Conduct](CODE_OF_CONDUCT.md) (Contributor Covenant, in Chinese).

- Change the OpenAPI contract first, then generate the server types and client code.
- Do not edit generated directories by hand: `server/internal/store/sqlc/`, `server/internal/http/gen/`, `server/proto/gen/` and so on.
- Do not commit `.env` files, certificates, private keys, kubeconfigs or any other credentials.
- By default, the control plane and `/m/` model gateway do not persist conversation bodies, prompts, or raw upstream errors, and workspaces/snapshots remain encrypted on the instance side; bounded scrubbed capture is permitted only when explicitly enabled via both platform and tenant D-129 opt-in switches, and plaintext secrets/keys/tokens must never be logged, persisted unencrypted, or echoed (see [`docs/runtime/spec-opt-in-switches.md`](docs/runtime/spec-opt-in-switches.md)).

## Related projects

`t3code/` is a separate private mirror submodule. Before changing it, also follow its own `AGENTS.md` / `CLAUDE.md` and the upstream toolchain conventions.

## License

OpenGent is licensed under the [GNU Affero General Public License v3.0](LICENSE) (`AGPL-3.0-only`). If you offer a modified version as a network service, you must make the corresponding source code available to its users (AGPL section 13).

The three SDKs under `sdk/` (Go, Python, TypeScript) are licensed under the [Apache License 2.0](sdk/go/LICENSE) (`Apache-2.0`), with the license text in each directory, so programs that use the SDKs are not bound by the AGPL.

The `t3code/` submodule and the Magpie code imported into `server/internal/modelgateway` keep their own MIT licenses (see `t3code/LICENSE` and [`server/internal/modelgateway/LICENSE.magpie`](server/internal/modelgateway/LICENSE.magpie)).
