# OpenGent

Multi-tenant remote Coding Agent platform (`server/` Go + Gin + PostgreSQL, `admin-web/` React 19 + Vite+ + Base UI, `sdk/` Go/Python/TypeScript). Architecture, PRD, ADRs, and runbooks live in `docs/README.md`.

## Commands (`Makefile` / `make help`)
- `make gen` — regenerate OpenAPI (`oapi-codegen`), `sqlc`, `buf` proto, K8s CRD, model-gateway digests, `REFERENCE.md`, and SDKs
- `make lint` — Go `golangci-lint`, Admin Web `typecheck` / `vp lint` / `fmt:check` / i18n parity, and doc link/header checks
- `make test` — Go unit tests (including structure, migration, OpenAPI, RLS, and domain purity guards) and Admin Web Vitest tests

## Non-Enforceable Security & Isolation Red Lines
- **Secrets & credentials**: Store secrets envelope-encrypted (`internal/secret`); APIs are write-only (`last4` only). Never log, echo, or audit plaintext secrets, tokens, or pairing credentials.
- **Model Gateway (`/m/…`) & credential substitution (`/p/…`)**: Use credential substitution by default (real keys stay in Gateway memory; stream bodies untouched). On `/m/…`, in-memory body parsing/rewrite is strictly limited to cross-protocol translation, upstream compat/failover, bounded continuation, and tenant-enabled loop guard, content routing, or in-memory rules-only PII masking. Never log, persist, or echo bodies; never inject/execute tools; restrict logs and ledgers strictly to the D-076 / D-122 metadata whitelist (`model`, `stream`, response `id`/`model`/`usage` token counts, `web_search_requests`, `stop_reason`/`finish_reason`, `request-id`).
- **Privacy & plaintext**: Never store or parse plaintext prompts, conversations, or workspace files on the control plane (snapshots are encrypted on the instance with instance-scoped data keys). Instances are member-private (`owner_id` check); admins must not enter other members' instances except via audited Break-glass.
- **Gateway auth & egress**: Strip `X-OpenGent-Authorization`, `og_ticket`, and `og_gw` before forwarding to instances. Platform cookies use `__Host-`; `og_gw` is host-only and instance-bound. Cloud metadata addresses are never allowed; private ranges are default-deny.
- **Audit & capabilities**: Every write and sensitive read must call `audit.Record(ctx, …)` (`audit_logs` is append-only). Skill/MCP/plugin configs reference secrets via env vars only (plaintext in tmpfs); unapproved plugin versions are never distributed; platform-mode instances block personal subscription login (R8).

## Workflow & Hygiene
- **Spec-first APIs**: Edit `server/api/openapi.yaml` → `make gen` → implement. Never rename or remove published `operationId`s.
- **Migrations**: Never edit merged migrations. Destructive schema changes must be two-step and stay forward-compatible with the previous server release.
- **`t3code/` submodule**: Follow its own `AGENTS.md` and toolchain. Keep local mode independent of platform services, gate platform behavior on `OPENGENT_REMOTE`, keep desktop signing material out of git, and preserve upstream MIT license notices.
- **Open decisions**: Do not unilaterally resolve open items in `docs/design/prd-opengent.md` §18.2; ask first.
- **Workspace hygiene**: 开发完成后清理不再需要的临时 worktree 与 `/tmp` 日志，**目标未完成不要删除**。
