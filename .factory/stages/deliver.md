# Stage: Deliver & Sync

Execute authorized PR, CI, artifact publication, or cross-repo submodule delivery steps in strict dependency order.

## Procedure

1. **Verify authorization & clean diff**: Confirm `review` returned `approved` on the exact current commit SHA and that every action below is within the granted `delivery` scope (`pr`, `merge`, `publish`, `deploy`).
2. **Distinguish dry-run vs publish commands**:
   - Uncommitted impact inspection: `make publish-plan INCLUDE_UNTRACKED=1`
   - Committed dry-run preview: `make pr-prep PR_PREP_ARGS="--dry-run"` (does not count as full verification proof)
   - Authorized PR prep & artifact ensure: `make pr-prep`
3. **Hard cross-repo order when `t3code/` changes (CI `images.yml` & `docker-bake.hcl` depend on remote `t3code:<10-char-rev>` artifacts)**:
   1. **Pre-merge PRD §11.6 & `dev-t3code-sync.md` gate**: Push `t3code` branch and open PR on `opengent7/t3code`. Before merging to `main`, confirm all `t3code` checks AND the required PRD §11.6 real-instance Web/Electron regression gate passed. If cross-repo UI/auth/desktop/runtime behavior changed and live-instance verification cannot run in the unattended environment, keep the `t3code` PR as a **Draft PR** (record check as `BLOCKED`) and stop at `handoff`—do NOT merge `t3code` `main` before regression sign-off.
   2. Once pre-merge gates pass, **merge `opengent7/t3code` PR strictly via merge commit (`--merge`, never squash/rebase)** so upstream ancestry is preserved, and record the resulting 40-char `MERGED_FULL_SHA`.
   3. Align build checkout and publish dual-arch artifacts strictly from `MERGED_FULL_SHA`:
      - Fetch `origin/main` in the actual build checkout (`<t3code-build-dir>`) and detach/reset it to `$MERGED_FULL_SHA`.
      - Verify `test "$(git -C <t3code-build-dir> rev-parse HEAD)" = "$MERGED_FULL_SHA"` BEFORE deriving tags or building (never build from a pre-merge PR branch tip).
      - Derive the 10-character artifact tag directly from the verified full SHA (`SHORT_REV="${MERGED_FULL_SHA:0:10}"`, matching `scripts/t3-version.sh`).
      - Build dual-arch archives once via `make t3-runtime`, publish via `make t3-publish`, and force-verify round-trip fetch against `$SHORT_REV` (`T3_REV="$SHORT_REV" T3_FORCE_FETCH=1 make t3-fetch`), verifying `.t3code-rev` equals `$SHORT_REV`.
   4. Switch back to the main-repo leg (`implement` → `review` → `deliver`) to update the `t3code` gitlink to `$MERGED_FULL_SHA`, update `docs/runtime/dev-t3code-sync.md` baseline table (per D-140, update `decisions.md` / `prd-opengent.md` only when cross-repo contracts, toolchains, external versions, or product behavior change), and apply any main-repo Gateway/Helm/Runtime adaptations.
   5. Run full main-repo gates: `make check-t3-sync`, `make lint`, `scripts/package-charts.sh`, and `cd server && go test . ./internal/gateway/... ./internal/version/...` (confirming `cors_contract_test.go` live submodule subtest actually ran, not skipped).
4. **PR creation, routing & CI handling**:
   - Create and link PR via `pull_request_create` (using `head` when working in a separate worktree) and route review per `.github/CODEOWNERS` (`@hxp0618` by default).
   - Never merge on workflow syntax errors (0 jobs) or real test failures.
   - **Authorized upstream sync billing-quota fallback (only for `t3-sync` automation)**: If GitHub Actions runners fail strictly due to account billing quota limits (valid job graph, not workflow error) AND all local CI-equivalent gates + `gitleaks` pass (and no cross-repo runtime/desktop regression requires Draft PR hold), merge is permitted with an explicit handoff reminder that `CI images.yml` did not run automatically.
   - For self-improvement proposals (`x-opengent.selfImprovement.autoMerge: false`):
     - Open PR (or **Draft PR** when design trade-offs exist) for maintainer review and **never auto-merge**;
     - PR body MUST list: recurring failure pattern, verbatim `link` evidence for every contributing failed thread, waste frequency counts, before/after verification results, and `CODEOWNERS` reviewer assignment;
     - Record `pr_opened` in the v2 ledger via `factoryctl finding-event` with exact `refType: "pr"`, `refUrl`, `categories`, and `taskKeys`.
