# Stage: Implement & Verify

Execute minimal, well-tested changes using a fast inner loop followed by full targeted gates.

## Procedure

1. **Workspace isolation**: Preserve any unrelated edits in the main checkout. When working on an independent branch/PR or alongside dirty files, work inside an isolated git worktree branched from the target base (default `origin/main`).
2. **Implement cleanly**:
   - Keep diffs minimal and scoped to the acceptance matrix.
   - Update or add focused regression tests that fail when the fix is reverted; avoid redundant literal-copying or internal-mock-only surplus tests.
3. **Fast inner-loop first (avoid repeated full-suite reruns)**:
   - **Go (`server/`)**: `cd server && go test ./internal/<pkg>/...` (add `-race` for concurrency/state-machine changes)
   - **Admin Web (`admin-web/`)**: `pnpm -C admin-web typecheck` + `pnpm -C admin-web exec vitest run <file>` + targeted `pnpm -C admin-web exec playwright test e2e/<spec>.spec.ts` when changing routes, navigation, dialogs, or user flows
   - **OpenAPI / SDK**: `make gen` → `make api-compat` → `make t3code-sdk CHECK=1`
   - **Factory Spec (`.factory/` / `factoryctl`)**: `make factory-check` + `cd server && go test -race ./internal/tools/factoryctl/...`
   - **`t3code/` submodule**: `vp test run <files>` / `vp run check <paths>` → `vp run check:changed`
4. **Full verification gates before review**:
   - Run `make lint` (includes `golangci-lint`, Admin Web `typecheck`/`lint`/`fmt:check`/i18n, `node scripts/check-doc-links.mjs`, `make factory-check`, and `actionlint` if installed) and relevant `make test` suites.
   - Record every check's explicit execution status (`PASS`, `FAIL`, `BLOCKED`, `NOT_RUN`, `SKIPPED`). Never treat a zero exit code from a script that skipped missing toolchains as `PASS`.

## Expected Output

Return base SHA, commit or working-tree diff fingerprint, structured verification table, and any known limitations or risks.
