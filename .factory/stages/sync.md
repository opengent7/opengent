# Stage: Upstream T3 Code Sync

Verify upstream `pingdotgg/t3code` baseline deltas and construct an authorized cross-repo sync work order aligned with `docs/runtime/dev-t3code-sync.md` and D-140.

## Procedure

1. **Read authoritative runbook & inspect workspaces**:
   - Read `docs/runtime/dev-t3code-sync.md` (registered under `x-opengent.runbooks.sync`) and inspect main checkout + `t3code/` git status/branches. Never disturb dirty uncommitted files; always isolate sync work in temporary git worktrees.
   - Check for any open sync PR or incomplete prior cross-repo delivery leg (e.g., `t3code` merged to `origin/main` while main-repo gitlink or artifact publish is pending) so interrupted runs resume cleanly instead of re-merging upstream.
2. **Sync upstream refs, refresh local tracking refs, & check delta**:
   - Run `scripts/sync-t3code-upstream.sh` (configuring `HTTPS_PROXY` if direct `github.com:443` fails) to push `pingdotgg/t3code` `main` and tags to `opengent7/t3code` `upstream/main`.
   - Explicitly refresh the local submodule/worktree remote tracking refs via `git -C <t3code-checkout> fetch origin --tags` so `origin/upstream/main` and `origin/main` are never evaluated from stale local refs.
   - Record all four commits distinctly: previous upstream baseline (from `dev-t3code-sync.md`), fresh `origin/upstream/main`, `opengent7/t3code` `origin/main`, and main-repo `t3code` gitlink. Verify `git merge-base --is-ancestor <prev-upstream-baseline> origin/main`.
   - If `origin/upstream/main` has no new commits beyond the last merged baseline and no delivery leg is pending, transition directly to `handoff` reporting `"无更新"`.
3. **Prepare authorized cross-repo work order (transition to `triage`)**:
   - **Leg 1 (`t3code` submodule)**:
     - Merge `origin/upstream/main` onto `chore/merge-upstream-<YYYYMMDD>` branched from `origin/main`, preserving OpenGent additions (`packages/opengent-*`, PRD §11.7 hooks) and i18n parity (`gt generate` + `vp fmt` + restoring OpenGent strings).
     - Run bidirectional integrity check (`grep -ci opengent` vs pre-merge baseline + overlapping-file upstream diff audit).
     - **Mandatory cross-repo boundary audit (even with 0 git conflicts)** via `git diff <prev-baseline>..origin/upstream/main -- apps/desktop scripts/build-desktop-artifact.ts apps/server/src/httpCors.ts packages/client-runtime apps/web/src/components/CommandPalette.tsx apps/web/src/state/shell.ts`:
       1. Desktop custom protocol / `Origin` (`t3code://app`), CORS allowed headers, or WebSocket handshake/auth changes affecting `server/internal/gateway/instance.go` or Helm `gateway.yaml`;
       2. Desktop artifact checks (`build-desktop-artifact.ts`) preserving `isOpengentDesktopBuild()` tiered gates;
       3. Platform-mode (`OPENGENT_REMOTE=1`) entry/project/thread/environment flows free of dead-end no-ops;
       4. `package.json` `engines.node` / `packageManager` / `apps/server` version upgrades requiring sync to `runtime/t3/build.Dockerfile` and `runtime/Dockerfile`.
     - Sync TypeScript SDK copy via `make t3code-sdk` and verify `make t3code-sdk CHECK=1`.
     - Verify `t3code` using current toolchain (`env -u OPENGENT_REMOTE` `vp run check` / `pnpm knip:check` / `pnpm i18n:check`, per-package tests covering `scripts/build-desktop-artifact.test.ts`, `apps/web/src/opengent/**`, `apps/desktop/src/opengent/**`, plus both default and `OPENGENT_REMOTE=1` Web builds; prove any local macOS environment-only failures against a pure upstream worktree).
     - **Pre-merge real-instance Web/Electron regression gate (PRD §11.6 & `docs/runtime/dev-t3code-sync.md`)**: Per `dev-t3code-sync.md`, complete real-instance Web/Electron regression verification **BEFORE merging the `opengent7/t3code` PR to `main`**. If cross-repo UI/auth/desktop/runtime paths changed and the unattended runner lacks a live OpenGent runtime or desktop harness, record that check explicitly as `BLOCKED`, keep the `t3code` PR as a **Draft PR** (do NOT merge `t3code` `main` prematurely), and transition to `handoff` for manual real-instance sign-off.
   - **Leg 2 (`deliver` → `t3code` merge commit → exact-HEAD checkout & `SHORT_REV="${MERGED_FULL_SHA:0:10}"` build/publish/fetch → main-repo `chore/bump-t3code-upstream-<YYYYMMDD>`)**:
     - Follow `.factory/stages/deliver.md` step 3 strictly: merge `t3code` PR only after Leg 1 gates (including PRD §11.6 pre-merge check) pass; switch the build checkout to `MERGED_FULL_SHA` and verify `HEAD == MERGED_FULL_SHA`; derive `SHORT_REV="${MERGED_FULL_SHA:0:10}"`; publish dual-arch artifacts via `make t3-runtime && make t3-publish`; and verify round-trip fetch via `T3_REV="$SHORT_REV" T3_FORCE_FETCH=1 make t3-fetch`.
     - Update main-repo `t3code` gitlink, `docs/runtime/dev-t3code-sync.md` ledger table, and D-140 commit trailers (`Upstream-Baseline`, `T3-Fork-PR`, `Cross-Repo-Audit`, `SDK-Sync`); update `decisions.md` / `prd-opengent.md` only when contracts, toolchains, versions, or product behavior changed.
     - Run `make check-t3-sync`, `make lint`, `scripts/package-charts.sh`, `cd server && go test . ./internal/gateway/... ./internal/version/...`, and `gitleaks`.
     - On unresolvable conflicts, contract breaks, or merge regressions: do NOT merge to `main`; keep branch as Draft PR and transition to `handoff` with failure summary.
