# Stage: Spec & Design

## Goal
Define a concise, verifiable technical design, compatibility/security verification matrix, and clean rollback path before modifying high-impact or cross-repo contracts.

## Deliverables
- Affected files/contracts and minimal architecture changes
- Concrete verification matrix (fast inner-loop checks, full module gates, cross-repo contract tests)
- Rollback path and human gate resolution (`approve` / `revise` / `stop` or `not_required`)

## Hard Boundaries
- **Spec-first APIs**: `server/api/openapi.yaml` → `make gen` → implementation; never remove or rename published `operationId`s (`make api-compat`).
- **Migrations**: Never edit merged migrations; keep destructive schema changes two-step and forward-compatible across rolling upgrades.
- **`t3code/` submodule**: Preserve local-mode independence, gate platform behavior on `OPENGENT_REMOTE`, keep desktop signing material out of git, and preserve upstream MIT notices.
- **Security red lines**: Preserve all `AGENTS.md` red lines (envelope-encrypted write-only secrets, default-off D-129 inspection switches, Gateway auth-header stripping, SSRF/cloud-metadata block, append-only `audit.Record`).

## Acceptance & Gate Criteria
- Proceed autonomously to `implement` once contracts, verification checks, and rollback path are concrete and authorized.
- Pause at the `decision` gate **only** when implementation depends on an unresolved open item in `docs/design/prd-opengent.md` §18.2 or requires irreversible/unauthorized actions; present concise options and trade-offs.
