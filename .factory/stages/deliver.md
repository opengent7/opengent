# Stage: Deliver & Sync

Execute authorized PR, CI, artifact publication, or cross-repo submodule delivery steps in strict dependency order.

## Procedure

1. **Verify authorization & clean diff**: Confirm `review` returned `approved` on the exact current commit SHA and that every action below is within the granted `delivery` scope (`pr`, `merge`, `publish`, `deploy`).
2. **Distinguish dry-run vs publish commands**:
   - Uncommitted impact inspection: `make publish-plan INCLUDE_UNTRACKED=1`
   - Committed dry-run preview: `make pr-prep PR_PREP_ARGS="--dry-run"` (does not count as full verification proof)
   - Authorized PR prep & artifact ensure: `make pr-prep`
3. **Hard cross-repo order when `t3code/` changes (CI `images.yml` & `docker-bake.hcl` depend on remote `t3code:<10-char-rev>` artifacts)**:
   1. Push `t3code` branch and open PR on `opengent7/t3code`; **merge strictly via merge commit (`--merge`, never squash/rebase)** so upstream ancestry is preserved.
   2. Record the merged `opengent7/t3code` `main` commit (`MERGED_FULL_SHA`) and its 10-character artifact tag (`SHORT_REV=$(git -C <t3code-build-dir> rev-parse --short=10 HEAD)`):
      - Fetch `origin/main` in the actual build checkout (`<t3code-build-dir>`) and detach/reset it to `MERGED_FULL_SHA`.
      - Verify `test "$(git -C <t3code-build-dir> rev-parse HEAD)" = "$MERGED_FULL_SHA"` BEFORE building (never build from a pre-merge PR branch tip).
      - Build dual-arch archives once via `make t3-runtime`, publish via `make t3-publish`, and force-verify round-trip fetch against the **10-character** `SHORT_REV` (`T3_REV="$SHORT_REV" T3_FORCE_FETCH=1 make t3-fetch`), verifying `.t3code-rev` equals `$SHORT_REV`.
   3. Switch back to the main-repo leg (`implement` → `review` → `deliver`) to update the `t3code` gitlink to `$MERGED_FULL_SHA`, update `docs/runtime/dev-t3code-sync.md` baseline table (per D-140, update `decisions.md` / `prd-opengent.md` only when cross-repo contracts, toolchains, external versions, or product behavior change), and apply any main-repo Gateway/Helm/Runtime adaptations.
   4. Run full main-repo gates: `make check-t3-sync`, `make lint`, `scripts/package-charts.sh`, and `cd server && go test . ./internal/gateway/... ./internal/version/...` (confirming `cors_contract_test.go` live submodule subtest actually ran, not skipped). Record PRD §11.6 live-instance Web/Electron regression status explicitly (`PASS` if executed against a live instance, or `BLOCKED` / Draft PR if cross-repo runtime/desktop surface changed without live-instance verification).
4. **PR creation, routing & CI handling**:
   - Create and link PR via `pull_request_create` (using `head` when working in a separate worktree) and route review per `.github/CODEOWNERS` (`@hxp0618` by default).
   - Never merge on workflow syntax errors (0 jobs) or real test failures.
   - **Authorized upstream sync billing-quota fallback (only for `t3-sync` automation)**: If GitHub Actions runners fail strictly due to account billing quota limits (valid job graph, not workflow error) AND all local CI-equivalent gates + `gitleaks` pass (and no cross-repo runtime/desktop regression requires Draft PR hold), merge is permitted with an explicit handoff reminder that `CI images.yml` did not run automatically.
   - For self-improvement proposals (`x-opengent.selfImprovement.autoMerge: false`):
     - Open PR (or **Draft PR** when design trade-offs exist) for maintainer review and **never auto-merge**;
     - PR body MUST list: recurring failure pattern, verbatim `link` evidence for every contributing failed thread, waste frequency counts, before/after verification results, and `CODEOWNERS` reviewer assignment;
     - Record `pr_opened` in the v2 ledger via `factoryctl finding-event` with exact `refType: "pr"`, `refUrl`, `categories`, and `taskKeys`.
