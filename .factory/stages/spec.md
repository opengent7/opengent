# Stage: Spec & Design

Produce a concise, verifiable implementation design before editing code on high-impact or cross-repo changes.

## Procedure

1. **Contract & compatibility analysis**:
   - API changes must follow spec-first order (`server/api/openapi.yaml` → `make gen` → implementation) and never remove or rename published `operationId`s (`make api-compat`).
   - Database schema changes must never edit merged migrations and must remain forward-compatible across rolling upgrades.
   - `t3code/` changes must preserve local-mode independence, gate platform behavior on `OPENGENT_REMOTE`, keep signing material out of git, and preserve upstream MIT notices.
   - Security changes must preserve all `AGENTS.md` red lines (envelope-encrypted write-only secrets, default-off D-129 inspection switches, Gateway auth-header stripping, SSRF/cloud-metadata block, append-only `audit.Record`).
2. **Verification & rollback plan**: Define the exact fast inner-loop checks, full module gates, cross-repo contract tests, and clean rollback path.
3. **Human gate check**: If implementation depends on an unresolved open item in `docs/design/prd-opengent.md` §18.2 or requires irreversible/unauthorized changes, pause at the `decision` gate with concise options and impact trade-offs.

## Expected Output

Record affected files/contracts, verification matrix, rollback plan, and gate resolution (`approve` / `revise` / `stop` or `not_required`).
