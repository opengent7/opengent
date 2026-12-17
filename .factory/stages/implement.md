# Stage: Implement & Verify

## Goal
Deliver the minimal, root-cause change and focused regression tests that satisfy the acceptance matrix, self-correcting autonomously through fast verification until all required gates pass.

## Deliverables
- Exact base SHA and commit or working-tree diff fingerprint
- Focused code changes + defect-catching regression tests (each failing if the fix is reverted; no tautological or internal-mock-only surplus tests)
- Structured verification table with explicit per-check statuses (`PASS`, `FAIL`, `BLOCKED`, `NOT_RUN`, `SKIPPED`) and any residual risks or external blockers

## Hard Boundaries
- Preserve unrelated dirty edits in the main checkout; isolate work in a git worktree branched from the target base (default `origin/main`) when working on an independent branch/PR or alongside uncommitted changes.
- Obey all `AGENTS.md` security, spec-first OpenAPI, migration, and `t3code/` boundaries.
- Never report a skipped check or zero-match test run as `PASS`.

## Acceptance & Verification Criteria
- **Autonomous error recovery**: When tests, linters, or builds fail, diagnose root causes and iterate within scope until clean; if one part is genuinely blocked by an external dependency or missing authorization, complete and verify all unblocked parts and report the exact blocker.
- **Fast inner-loop during iteration**:
  - Diff-scoped preflight: `make harness-preflight BASE=origin/main` / `make harness-fast`
  - **Go (`server/`)**: `cd server && go test ./internal/<pkg>/...` (add `-race` for concurrency/state-machine changes)
  - **Admin Web (`admin-web/`)**: `pnpm -C admin-web typecheck` + `pnpm -C admin-web exec vitest run <file>` + targeted `pnpm -C admin-web exec playwright test e2e/<spec>.spec.ts` for route/navigation/dialog/flow changes
  - **OpenAPI / SDK**: `make gen` → `make api-compat` → `make t3code-sdk CHECK=1`
  - **Factory Spec (`.factory/` / `factoryctl`)**: `make factory-check` + `cd server && go test -race ./internal/tools/factoryctl/...`
  - **`t3code/` submodule**: `vp test run <files>` / `vp run check <paths>` → `vp run check:changed`
- **Closeout gates before `review`**: Run full `make lint` (Go, Admin Web, doc links, `make factory-check`, `actionlint` if installed) and relevant `make test` suites once on the converged diff, and self-audit the final diff for bugs, missing states, and edge cases.
