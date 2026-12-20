# Stage: Deliver & Sync

## Goal
Ship the reviewed, approved change through the authorized delivery leg (PR, CI, artifact publish, or cross-repo submodule sequence) with verified digests, clean CI/local gates, and intact release ordering.

## Deliverables
- Linked PR URL(s) (via `pull_request_create`, using `head` for worktrees, routed per `.github/CODEOWNERS` `@hxp0618`)
- Verified CI / local gate statuses, published artifact digests/tags (when applicable), or exact blocking reason
- For self-improvement proposals: PR body with recurring failure pattern, verbatim `link` evidence for every contributing failed thread, waste frequency counts, before/after verification results, `CODEOWNERS` assignment, and `pr_opened` recorded via `factoryctl finding-event` (`refType: "pr"`, `refUrl`, `categories`, `taskKeys`)

## Hard Boundaries & Authorization Gates
- Require `review` verdict `approved` on the exact current commit SHA and execute strictly within granted `delivery` scope (`pr`, `merge`, `publish`, `deploy`).
- Distinguish inspection from publication: `make publish-plan INCLUDE_UNTRACKED=1` (uncommitted impact) and `make pr-prep PR_PREP_ARGS="--dry-run"` (preview only, not full proof) vs `make pr-prep` (authorized PR prep & artifact ensure).
- Never merge on workflow syntax errors (0 jobs) or real test failures.
- **Self-improvement proposals (`x-opengent.selfImprovement.autoMerge: false`)**: open PR (or **Draft PR** when design trade-offs exist) for maintainer review and **never auto-merge**.
- **Billing-quota fallback (authorized `t3-sync` or user-authorized merges only; never `selfImprovement.autoMerge: false` PRs)**: if GitHub Actions runners fail strictly due to account billing quota limits (valid job graph, not workflow error or real test failure) AND all local CI-equivalent gates mirroring `.github/workflows/ci.yml` (at minimum `make lint`, `make test`, `make test-race`, `make gen` + clean `git diff --exit-code` & `make api-compat` when contracts change, `make vuln` / `pnpm test:dependency-security`, `gitleaks`, `make factory-check` + `factoryctl -race`, plus `make check-t3-sync` and applicable SDK/E2E suites) plus required independent review (`reviewMode: "single"` via `Codex gpt-6.3-astra` `approved` with 0 `blocker` / 0 `should_fix`, or `reviewMode: "dual"` with all reviewers `approved` when explicitly requested) pass—with no Draft PR hold—merge is permitted with an explicit handoff reminder that `CI images.yml` did not run automatically.

## Acceptance Criteria — Cross-Repo `t3code/` Release Order
Because CI `images.yml` and `docker-bake.hcl` depend on remote `t3code:<10-char-rev>` artifacts, any `t3code/` change must satisfy this exact sequence:
1. **Pre-merge PRD §11.6 & `dev-t3code-sync.md` gate**: Push `t3code` branch and open PR on `opengent7/t3code`. Confirm all `t3code` checks, independent GPT (`Codex gpt-6.3-astra`, `medium`) blind review (`reviewMode: "single"`, `approved`, 0 `blocker` / 0 `should_fix`; Claude is not required), AND the PRD §11.6 real-instance Web/Electron regression gate pass before merging to `main`. Whenever live PRD §11.6 verification cannot run unattended (and no explicit maintainer sign-off has been granted), keep the `t3code` PR as a **Draft PR** (`BLOCKED`) with the full merge-result boundary-impact summary per `.factory/stages/sync.md` and stop at `handoff`.
2. **Preserve upstream ancestry**: Merge `opengent7/t3code` PR strictly via merge commit (`--merge`, never squash/rebase) and record the 40-char `MERGED_FULL_SHA`.
3. **Publish & round-trip verify from `MERGED_FULL_SHA`**: Fetch `origin/main` in `<t3code-build-dir>`, detach/reset to `$MERGED_FULL_SHA`, verify `test "$(git -C <t3code-build-dir> rev-parse HEAD)" = "$MERGED_FULL_SHA"`, derive `SHORT_REV="${MERGED_FULL_SHA:0:10}"` (matching `scripts/t3-version.sh`), build & publish once (`make t3-runtime && make t3-publish`), and force-verify round-trip fetch (`T3_REV="$SHORT_REV" T3_FORCE_FETCH=1 make t3-fetch`, verifying `.t3code-rev == $SHORT_REV`).
4. **Main-repo leg (`implement` → `review` → `deliver`)**: Update `t3code` gitlink to `$MERGED_FULL_SHA`, update `docs/runtime/dev-t3code-sync.md` baseline table (per D-140, update `decisions.md` / `prd-opengent.md` only when contracts, toolchains, versions, or product behavior change), apply any Gateway/Helm/Runtime adaptations, and pass `make check-t3-sync`, `make lint`, `scripts/package-charts.sh`, and `cd server && go test . ./internal/gateway/... ./internal/version/...` (confirming `cors_contract_test.go` live submodule subtest actually ran, not skipped).
