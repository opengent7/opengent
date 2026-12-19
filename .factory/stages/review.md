# Stage: Independent Review

## Goal
Provide an independent, read-only production-ownership audit bound to the exact diff or commit fingerprint from `implement`, catching real defects, security violations, contract breaks, and product gaps.

## Deliverables
A structured review output conforming to `.factory/contracts/stage-result.schema.json`:
- Bound `reviewedRevision` matching Foreman's brief (`reviewMode: "single"` or `"dual"`; when `"dual"`, include `reviewers[]` with >= 2 distinct model entries each echoing the exact same `reviewedRevision` string, model identity, verdict, and `threadLink`)
- Verdict (`approved`, `changes_requested`, or `blocked`)
- Impact-ranked findings (`blocker`, `should_fix`, `suggestion`) backed by concrete evidence (`file:line`, failing command, or missing state) and exact corrective actions

## Hard Boundaries
- **No double delegation**: Foreman dispatches `review` to `.factory/workers/reviewer/worker.md` via a fresh `delegate_task` (`role: "review"`) per revision (never reusing an earlier review turn via `t3_thread_send`); Reviewer runs directly in read-only mode and must **not** spawn nested reviewer subagents or edit Builder's checkout.
- **Dual-model blind review for high-risk changes**: For `t3-sync` Leg 1, architecture borrowing/redesigns, security/isolation/workflow/harness refactors, and major `/goal` closures, Foreman dispatches **both** `Claude Opus 5.5` and `Codex gpt-6.3-astra` at `medium` effort in parallel via `delegate_task` `target.options` for independent full-scope blind review (no siloed split, no silent substitution if a model is unavailable; single-model default reviews keep `.factory/workers/reviewer/worker.md`'s `high` setting). Emit `reviewMode: "dual"` with both distinct `reviewers[]` bound to the exact current `reviewedRevision`; both must return `approved` before `deliver`. One revision equals one fix round re-reviewed by both models, bounded by `x-opengent.maxRevisionsPerLeg: 2` before transitioning to `blocked` / `handoff` to surface remaining trade-offs.
- **Exact revision binding**: Verify the actual commit SHA or working-tree diff hash matches Foreman's brief; never review a stale checkout or fresh worktree missing uncommitted Builder edits.
- **Revision invalidation**: Any post-review edit invalidates a prior `approved` verdict and requires a fresh `review` on the new revision (bounded by `x-opengent.maxRevisionsPerLeg: 2`).

## Acceptance Checklist
- `AGENTS.md` security, secret-handling, tenant-isolation, and audit red lines;
- OpenAPI / migration backward compatibility and `t3code/` cross-repo contracts (Origin, CORS, WebSocket, SDK copy, desktop payload guard);
- Verification integrity (claimed checks actually ran; no skipped checks disguised as green; regression tests fail if the fix is reverted);
- Root-cause fix quality (code/tooling/test fixes rather than prompt-only workarounds).
