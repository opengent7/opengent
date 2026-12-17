# OpenGent

Multi-tenant remote Coding Agent platform (`server/` Go + Gin + PostgreSQL, `admin-web/` React 19 + Vite+ + Base UI, `sdk/` Go/Python/TypeScript). Architecture, PRD, ADRs, and runbooks live in `docs/README.md`.

## Commands (`Makefile` / `make help`)
- `make gen` — regenerate OpenAPI (`oapi-codegen`), `sqlc`, `buf` proto, K8s CRD, model-gateway digests, `REFERENCE.md`, and SDKs
- `make lint` — Go `golangci-lint`, Admin Web `typecheck` / `vp lint` / `fmt:check` / i18n parity, and doc link/header checks
- `make test` — Go unit tests (including structure, migration, OpenAPI, RLS, and domain purity guards) and Admin Web Vitest tests
- `make e2e` — Admin Web Playwright E2E suite (`make test` excludes E2E; run targeted `pnpm -C admin-web exec playwright test e2e/<spec>.spec.ts` when changing `admin-web` routes, navigation, dialogs, or user flows)
- `make harness-preflight BASE=origin/main` — fast diff-scoped preflight (changed Go packages, OpenAPI/`sdk/go` compat, doc links, Admin Web convention/queryKey/audit/i18n guards)

## Non-Enforceable Security & Isolation Red Lines
- **Secrets & credentials**: Store secrets envelope-encrypted (`internal/secret`); APIs are write-only (`last4` only). Never log, echo, or audit plaintext secrets, tokens, or pairing credentials.
- **Model Gateway (`/m/…`) & credential substitution (`/p/…`)**: Use credential substitution by default (real keys stay in Gateway memory; `/p/…` stream bodies untouched). On `/m/…`, default behavior follows the conservative D-076 / D-122 / D-127 baseline (metadata-only logs/ledgers, no body persistence or upstream error echo, no tool injection/execution, bounded declarative no-regex policies, digest-verified connectors). Per D-129, relaxing body logging/archiving, upstream error echo, gateway tool/content capabilities, extended policy rules/regex/hooks, or connector/plugin scope is permitted when gated behind explicit platform/tenant opt-in switches (off by default); plaintext secrets, API keys, and tokens must still never be logged, persisted unencrypted, or echoed.
- **Privacy & plaintext**: Control-plane/gateway plaintext prompt, conversation, or response persistence/inspection is off by default and permitted only when explicitly enabled via platform/tenant opt-in switches (D-129); workspace snapshots remain encrypted on the instance with instance-scoped data keys. Instances are member-private (`owner_id` check); admins must not enter other members' instances except via audited Break-glass.
- **Gateway auth & egress**: Strip `X-OpenGent-Authorization`, `og_ticket`, and `og_gw` before forwarding to instances. Platform cookies use `__Host-`; `og_gw` is host-only and instance-bound. Cloud metadata addresses are never allowed; private ranges are default-deny.
- **Audit & capabilities**: Every write and sensitive read must call `audit.Record(ctx, …)` (`audit_logs` is append-only). Skill/MCP/plugin configs reference secrets via env vars only (plaintext in tmpfs); unapproved plugin versions are not distributed unless explicitly allowed by platform/tenant policy; platform-mode instances block personal subscription login by default (R8) and may allow it via explicit platform/tenant opt-in switches (D-129).

## Execution & Verification Defaults
- **Outcome & acceptance first**: Anchor every task on the target outcome, concrete deliverables, hard boundaries, and verifiable acceptance criteria; determine the cleanest implementation path autonomously within scope.
- **Continuous execution & autonomous recovery**: When an approach hits an obstacle, diagnose the root cause, change approach within scope, and keep going. Stop only for explicit user instructions, security/isolation red lines, unresolved PRD §18.2 open decisions, or genuine external blockers; when one part is blocked, finish all unblocked parts and report exactly what remains and why. Cap ad-hoc cross-model review ping-pong at <= 2 fix-and-recheck rounds before surfacing remaining trade-offs to the user, and set bounded notification timeouts on background image builds/pulls/pushes.
- **Evidence-based technical judgment**: Inspect primary evidence (HTTP responses, `server`/`gateway` logs, target/project/member state, failing commands) before forming hypotheses. When pushed back on, evaluate on the merits—defend reasoning if evidence holds, investigate if unsure, and name and fix the exact mistake if wrong.
- **Direct verification & self-audit**: For tasks with code or config changes, iterate with `make harness-preflight BASE=origin/main` / `make harness-fast`, run full `make lint && make test` once at closeout (plus targeted Playwright E2E for `admin-web` route/dialog/flow changes, `go-cmd-wiring-parity` for new backend packages, and `make publish-plan` / `scripts/publish-changed.sh` so rollouts include every affected binary), and self-audit before handoff; for read-only queries/reviews, verify against task-specific evidence. Report every check honestly as `PASS / FAIL / BLOCKED / NOT_RUN` without auto-refreshing baselines.
- **Long-run progress**: On long runs, send brief updates at natural milestones (~60s) and continue.

## Workflow & Hygiene
- **Spec-first APIs**: Edit `server/api/openapi.yaml` → `make gen` → implement. Never rename or remove published `operationId`s.
- **Software Factory**: Unified delivery, scoring, and scheduled automation specs live in `.factory/factory.yaml` (Open Factory Spec v0.1 + `x-opengent`). Validate changes with `make factory-check` (included in `make lint`).
- **Migrations**: Never edit merged migrations. Destructive schema changes must be two-step and stay forward-compatible with the previous server release.
- **`t3code/` submodule**: Follow its own `AGENTS.md` and toolchain. Keep local mode independent of platform services, gate platform behavior on `OPENGENT_REMOTE`, keep desktop signing material out of git, and preserve upstream MIT license notices.
- **Open decisions**: Do not unilaterally resolve open items in `docs/design/prd-opengent.md` §18.2; ask first.
- **Shift-down invariants**: Push recurring review or regression checks down from prompt rules into L1–L6 mechanical checks (`.agents/skills/opengent-harness/SKILL.md`).
- **Workspace hygiene**: 开发完成后清理不再需要的临时 worktree 与 `/tmp` 日志，**目标未完成不要删除**。
