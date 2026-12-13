# Stage: Independent Review

Perform a read-only cross-model review bound to the exact diff or commit fingerprint produced in `implement`.

## Role Boundary (No Double Delegation)

- **Foreman** dispatches the `review` stage to the `reviewer` worker (`.factory/workers/reviewer/worker.md`) via a fresh `delegate_task` (`role: "review"`, bound to the exact commit SHA or worktree diff). Every re-review after fixes must be a new `delegate_task`, never reusing an earlier review turn via `t3_thread_send`.
- **Reviewer** executes this stage directly in read-only mode and **must NOT spawn another nested reviewer subagent/delegate**.

## Procedure

1. **Verify bound revision**: Confirm the exact commit SHA or working-tree diff hash under review matches Foreman's brief. Never review a fresh worktree created from parent `HEAD` if Builder's edits are uncommitted—verify the actual changed tree or committed revision.
2. **Audit checklist**:
   - `AGENTS.md` security, secret-handling, tenant-isolation, and audit red lines;
   - OpenAPI / migration compatibility and `t3code/` cross-repo boundaries (Origin, CORS, WebSocket, SDK copy, desktop payload guard);
   - Verification integrity (every claimed check actually ran; no skipped tests disguised as green; regression tests fail when production fix is reverted);
   - Root-cause fix quality (engineering/script/test defects fixed in code rather than papered over with prompt text alone).
3. **Verdict & revision budget**:
   - Return `approved`, `changes_requested`, or `blocked` bound to `reviewedRevision` (conforming to `.factory/contracts/stage-result.schema.json`).
   - Any post-review edit invalidates the prior `approved` verdict and requires Foreman to dispatch a fresh `review` on the new revision (bounded by `x-opengent.maxRevisionsPerLeg: 2`).
