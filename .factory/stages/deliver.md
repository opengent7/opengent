# Stage: Deliver & Sync

Execute authorized PR, CI, artifact publication, or cross-repo submodule delivery steps in strict dependency order.

## Procedure

1. **Verify authorization & clean diff**: Confirm `review` returned `approved` on the exact current commit SHA and that every action below is within the granted `delivery` scope (`pr`, `merge`, `publish`, `deploy`).
2. **Distinguish dry-run vs publish commands**:
   - Uncommitted impact inspection: `make publish-plan INCLUDE_UNTRACKED=1`
   - Committed dry-run preview: `make pr-prep PR_PREP_ARGS="--dry-run"` (does not count as full verification proof)
   - Authorized PR prep & artifact ensure: `make pr-prep`
3. **Hard cross-repo order when `t3code/` changes (CI `images.yml` & `docker-bake.hcl` depend on remote `t3code:<rev>` artifacts)**:
   1. Push `t3code` branch and open PR on `opengent7/t3code`; **merge strictly via merge commit (`--merge`, never squash/rebase)** so upstream ancestry is preserved.
   2. Resolve merged `opengent7/t3code` `main` HEAD SHA (`new_t3_rev`), build dual-arch archives once via `make t3-runtime`, publish via `make t3-publish`, and force-verify round-trip fetch against the exact new SHA (`T3_REV="$new_t3_rev" T3_FORCE_FETCH=1 make t3-fetch`).
   3. Switch back to the main-repo leg (`implement` → `review` → `deliver`) to update the `t3code` gitlink, `docs/runtime/dev-t3code-sync.md` baseline table (per D-140, update `decisions.md` / `prd-opengent.md` only when cross-repo contracts, toolchains, external versions, or product behavior change), and any main-repo Gateway/Helm/Runtime adaptations.
   4. Run full main-repo gates: `make check-t3-sync`, `make lint`, `scripts/package-charts.sh`, and `cd server && go test . ./internal/gateway/... ./internal/version/...` (confirming `cors_contract_test.go` live submodule subtest actually ran, not skipped).
4. **PR creation, routing & CI handling**:
   - Create and link PR via `pull_request_create` (using `head` when working in a separate worktree) and route review per `.github/CODEOWNERS` (`@hxp0618` by default).
   - Never merge on workflow syntax errors (0 jobs) or real test failures.
   - **Authorized upstream sync billing-quota fallback (only for `t3-sync` automation)**: If GitHub Actions runners fail strictly due to account billing quota limits (valid job graph, not workflow error) AND all local CI-equivalent gates + `gitleaks` pass, merge is permitted with an explicit handoff reminder that `CI images.yml` did not run automatically.
   - For self-improvement proposals (`x-opengent.selfImprovement.autoMerge: false`), open PR for maintainer review and **never auto-merge**; record `pr_opened` in the v2 ledger via `factoryctl finding-event`.
