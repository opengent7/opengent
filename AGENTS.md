# OpenGent

Multi-tenant remote Coding Agent platform (`server/` Go + Gin + PostgreSQL, `admin-web/` React 19 + Vite+ + Base UI, `sdk/` Go/Python/TypeScript). Architecture, PRD, ADRs, and runbooks live in `docs/README.md`.

## Commands (`Makefile` / `make help`)
- `make gen` — regenerate OpenAPI (`oapi-codegen`), `sqlc`, `buf` proto, K8s CRD, model-gateway digests, `REFERENCE.md`, and SDKs
- `make lint` — Go `golangci-lint`, Admin Web `typecheck` / `vp lint` / `fmt:check` / i18n parity, and doc link/header checks
- `make test` — Go unit tests (including structure, migration, OpenAPI, RLS, and domain purity guards) and Admin Web Vitest tests
- `make e2e` — Admin Web Playwright E2E suite (`make test` excludes E2E; run targeted `pnpm -C admin-web exec playwright test e2e/<spec>.spec.ts` when changing `admin-web` routes, navigation, dialogs, or user flows)
- **Fast inner-loop first**: Run `make harness-preflight BASE=origin/main` as the single diff-scoped preflight for changed Go package lint/tests, OpenAPI/`sdk/go` compatibility, doc links, and Admin Web convention/queryKey/audit/i18n guards before full `make lint && make test`.

## Non-Enforceable Security & Isolation Red Lines
- **Secrets & credentials**: Store secrets envelope-encrypted (`internal/secret`); APIs are write-only (`last4` only). Never log, echo, or audit plaintext secrets, tokens, or pairing credentials.
- **Model Gateway (`/m/…`) & credential substitution (`/p/…`)**: Use credential substitution by default (real keys stay in Gateway memory; `/p/…` stream bodies untouched). On `/m/…`, default behavior follows the conservative D-076 / D-122 / D-127 baseline (metadata-only logs/ledgers, no body persistence or upstream error echo, no tool injection/execution, bounded declarative no-regex policies, digest-verified connectors). Per D-129, relaxing body logging/archiving, upstream error echo, gateway tool/content capabilities, extended policy rules/regex/hooks, or connector/plugin scope is permitted when gated behind explicit platform/tenant opt-in switches (off by default); plaintext secrets, API keys, and tokens must still never be logged, persisted unencrypted, or echoed.
- **Privacy & plaintext**: Control-plane/gateway plaintext prompt, conversation, or response persistence/inspection is off by default and permitted only when explicitly enabled via platform/tenant opt-in switches (D-129); workspace snapshots remain encrypted on the instance with instance-scoped data keys. Instances are member-private (`owner_id` check); admins must not enter other members' instances except via audited Break-glass.
- **Gateway auth & egress**: Strip `X-OpenGent-Authorization`, `og_ticket`, and `og_gw` before forwarding to instances. Platform cookies use `__Host-`; `og_gw` is host-only and instance-bound. Cloud metadata addresses are never allowed; private ranges are default-deny.
- **Audit & capabilities**: Every write and sensitive read must call `audit.Record(ctx, …)` (`audit_logs` is append-only). Skill/MCP/plugin configs reference secrets via env vars only (plaintext in tmpfs); unapproved plugin versions are not distributed unless explicitly allowed by platform/tenant policy; platform-mode instances block personal subscription login by default (R8) and may allow it via explicit platform/tenant opt-in switches (D-129).

## Workflow & Hygiene
- **Spec-first APIs**: Edit `server/api/openapi.yaml` → `make gen` → implement. Never rename or remove published `operationId`s.
- **Software Factory**: Unified delivery, scoring, and scheduled automation specs live in `.factory/factory.yaml` (Open Factory Spec v0.1 + `x-opengent`). Validate changes with `make factory-check` (included in `make lint`).
- **Migrations**: Never edit merged migrations. Destructive schema changes must be two-step and stay forward-compatible with the previous server release.
- **`t3code/` submodule**: Follow its own `AGENTS.md` and toolchain. Keep local mode independent of platform services, gate platform behavior on `OPENGENT_REMOTE`, keep desktop signing material out of git, and preserve upstream MIT license notices.
- **Open decisions**: Do not unilaterally resolve open items in `docs/design/prd-opengent.md` §18.2; ask first.
- **Verification harness & shift-down**: Run `make harness-fast` on non-trivial changes and follow `.agents/skills/opengent-harness/SKILL.md` to push invariants down to layers 1–6. Batch fixes per review round, verify intermediate rounds with `make harness-preflight` instead of repeated full-suite reruns, cap ad-hoc cross-model review ping-pong at <= 2 fix-and-recheck rounds before surfacing remaining trade-offs to the user, and run full `make lint && make test` once at closeout (never auto-refresh baselines or claim skipped/blocked checks passed).
- **Evidence & rollout discipline**: Inspect primary evidence (HTTP responses, `server`/`gateway` logs, and target/project/member state) before forming hypotheses. Verify `server/cmd/*` binary wiring (`go-cmd-wiring-parity`) before claiming backend features complete, roll out all affected binaries reported by `make harness-changed` / `make publish-plan` (`scripts/publish-changed.sh`) rather than hand-picking single components, and set bounded notification timeouts on background image builds/pulls/pushes.
- **Workspace hygiene**: 开发完成后清理不再需要的临时 worktree 与 `/tmp` 日志，**目标未完成不要删除**。
