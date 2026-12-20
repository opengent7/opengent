# Stage: Independent Review

## Goal
Provide an independent, read-only production-ownership audit bound to the exact diff or commit fingerprint from `implement`, catching real defects, security violations, contract breaks, and product gaps.

## Deliverables
A structured review output conforming to `.factory/contracts/stage-result.schema.json`:
- Bound `reviewedRevision` matching Foreman's brief with an explicit `reviewMode` (`"single"` by default, or `"dual"` when explicitly requested; omitting `reviewMode` is retained solely for historical record compatibility and must not be used for new review approvals). Include `reviewers[]` entries each echoing the exact same `reviewedRevision` string, model identity, verdict, and `threadLink`—1 entry matching the configured GPT reviewer model in `.factory/workers/reviewer/worker.md` for `"single"`, or >= 2 distinct recognized model families for `"dual"`
- Verdict (`approved`, `changes_requested`, or `blocked`)
- Impact-ranked findings (`blocker`, `should_fix`, `suggestion`) backed by concrete evidence (`file:line`, failing command, or missing state) and exact corrective actions

## Hard Boundaries
- **No double delegation**: Foreman dispatches `review` to `.factory/workers/reviewer/worker.md` via a fresh `delegate_task` (`role: "review"`) per revision (never reusing an earlier review turn via `t3_thread_send`); Reviewer runs directly in read-only mode and must **not** spawn nested reviewer subagents or edit Builder's checkout.
- **Independent GPT blind review for high-risk changes**: For `t3-sync` Leg 1, architecture borrowing/redesigns, security/isolation/workflow/harness refactors, and major `/goal` closures, Foreman dispatches `Codex gpt-6.3-astra` at `medium` effort via `delegate_task` `target.options` for independent full-scope blind review (Claude is not required; no silent substitution if the requested model is unavailable). Emit `reviewMode: "single"` with the bound `reviewers[]` entry matching the exact current `reviewedRevision`; verdict must be `approved` with 0 `blocker` and 0 `should_fix` before `deliver`. When `reviewMode: "dual"` is explicitly requested, dispatch >= 2 distinct model families in parallel and require every reviewer to return `approved` on the exact current `reviewedRevision`. One revision equals one fix round re-reviewed on the updated revision, bounded by `x-opengent.maxRevisionsPerLeg: 2` before transitioning to `blocked` / `handoff` to surface remaining trade-offs.
- **Exact revision binding**: Verify the actual commit SHA or working-tree diff hash matches Foreman's brief; never review a stale checkout or fresh worktree missing uncommitted Builder edits.
- **Revision invalidation**: Any post-review edit invalidates a prior `approved` verdict and requires a fresh `review` on the new revision (bounded by `x-opengent.maxRevisionsPerLeg: 2`).

## Acceptance Checklist
- `AGENTS.md` security, secret-handling, tenant-isolation, and audit red lines;
- OpenAPI / migration backward compatibility and `t3code/` cross-repo contracts (Origin, CORS, WebSocket, SDK copy, desktop payload guard);
- Verification integrity (claimed checks actually ran; no skipped checks disguised as green; regression tests fail if the fix is reverted);
- Root-cause fix quality (code/tooling/test fixes rather than prompt-only workarounds).
