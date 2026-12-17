# Stage: Upstream T3 Code Sync

## Goal
Detect upstream `pingdotgg/t3code` baseline deltas (or incomplete prior cross-repo delivery legs) and drive an authorized, contract-verified cross-repo synchronization aligned with `docs/runtime/dev-t3code-sync.md` and D-140.

## Deliverables
- Fresh four-commit baseline inventory: previous upstream baseline (from `dev-t3code-sync.md`), fresh `origin/upstream/main`, `opengent7/t3code` `origin/main`, and main-repo `t3code` gitlink (verified `git merge-base --is-ancestor <prev-upstream-baseline> origin/main`)
- Either a `"无更新"` handoff (when no new upstream commits exist and no delivery leg is pending) OR an authorized cross-repo work order routed to `triage` covering Leg 1 (`t3code`) and Leg 2 (artifact publish + main-repo gitlink/adaptations)

## Hard Boundaries
- Read `docs/runtime/dev-t3code-sync.md` (`x-opengent.runbooks.sync`) first; never touch dirty uncommitted files in main checkout or `t3code/`—isolate sync work in temporary git worktrees.
- Resume any open sync PR or incomplete prior leg instead of re-merging upstream.
- Only run `scripts/sync-t3code-upstream.sh` (using `HTTPS_PROXY` if direct `github.com:443` fails) when upstream sync remote writes are authorized, as it pushes `upstream/main` and tags to `opengent7/t3code`; then refresh local tracking refs via `git -C <t3code-checkout> fetch origin --tags` before evaluating deltas. For read-only delta checks, inspect via read-only queries (`git ls-remote` / local `git fetch`).
- **Pre-merge PRD §11.6 gate**: Do NOT merge `opengent7/t3code` PR to `main` if cross-repo UI/auth/desktop/runtime paths changed and real-instance Web/Electron verification cannot run unattended—record `BLOCKED`, keep as **Draft PR**, and hand off.
- On unresolvable conflicts, contract breaks, or merge regressions: never merge to `main`; keep as **Draft PR** and transition to `handoff` with failure summary.

## Acceptance Criteria (Cross-Repo Work Order)
- **Leg 1 (`t3code` submodule on `chore/merge-upstream-<YYYYMMDD>` from `origin/main`)**:
  - Merge `origin/upstream/main` into `chore/merge-upstream-<YYYYMMDD>` branched from `origin/main` and verify `git merge-base --is-ancestor <newUpstreamHead> HEAD`, while preserving OpenGent additions (`packages/opengent-*`, PRD §11.7 hooks) and i18n parity (`gt generate` + `vp fmt` + restoring OpenGent strings); pass bidirectional integrity check (`grep -ci opengent` vs pre-merge baseline + overlapping-file upstream diff audit).
  - Run mandatory cross-repo boundary audit (even with 0 git conflicts) via `git diff <prev-baseline>..origin/upstream/main -- apps/desktop scripts/build-desktop-artifact.ts apps/server/src/httpCors.ts packages/client-runtime apps/web/src/components/CommandPalette.tsx apps/web/src/state/shell.ts` checking: (1) desktop custom protocol/`Origin` (`t3code://app`), CORS headers, WebSocket handshake/auth vs `server/internal/gateway/instance.go` & Helm `gateway.yaml`; (2) `build-desktop-artifact.ts` preserving `isOpengentDesktopBuild()` tiered gates; (3) `OPENGENT_REMOTE=1` flows free of dead-end no-ops; (4) `package.json` `engines.node`/`packageManager`/`apps/server` bumps synced to `runtime/t3/build.Dockerfile` & `runtime/Dockerfile`.
  - Sync TypeScript SDK copy (`make t3code-sdk && make t3code-sdk CHECK=1`) and pass `env -u OPENGENT_REMOTE` `vp run check`, `pnpm knip:check`, `pnpm i18n:check`, per-package tests (`scripts/build-desktop-artifact.test.ts`, `apps/web/src/opengent/**`, `apps/desktop/src/opengent/**`), and both default + `OPENGENT_REMOTE=1` Web builds (proving any local macOS environment-only failures against a pure upstream worktree).
- **Leg 2 (`deliver` → exact `MERGED_FULL_SHA` dual-arch publish → main-repo `chore/bump-t3code-upstream-<YYYYMMDD>`)**:
  - Follow `.factory/stages/deliver.md` cross-repo release order strictly (`HEAD == MERGED_FULL_SHA`, `SHORT_REV="${MERGED_FULL_SHA:0:10}"`, `make t3-runtime && make t3-publish`, round-trip `T3_REV="$SHORT_REV" T3_FORCE_FETCH=1 make t3-fetch`).
  - Update main-repo `t3code` gitlink, `docs/runtime/dev-t3code-sync.md` ledger table, and D-140 commit trailers (`Upstream-Baseline`, `T3-Fork-PR`, `Cross-Repo-Audit`, `SDK-Sync`); update `decisions.md`/`prd-opengent.md` only when contracts, toolchains, versions, or product behavior changed.
  - Pass `make check-t3-sync`, `make lint`, `scripts/package-charts.sh`, `cd server && go test . ./internal/gateway/... ./internal/version/...`, and `gitleaks`.
