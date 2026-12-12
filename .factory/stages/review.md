# Stage: Independent Review

Conduct a read-only cross-model review bound to the exact diff or commit fingerprint produced in `implement`.

## Procedure

1. **Bind revision**: Confirm the exact commit SHA or working-tree diff hash under review. Never run a reviewer in a fresh worktree created from parent `HEAD` if Builder's edits are still uncommitted—either commit to a branch first or inspect the exact worktree containing Builder's diff.
2. **Independent cross-model audit**: Dispatch a new `delegate_task` (`role: "review"`) using the Reviewer worker definition (`.factory/workers/reviewer/worker.md`). Every re-review after fixes must be a fresh `delegate_task`, never reusing an old review turn via `t3_thread_send`.
3. **Audit checklist**:
   - `AGENTS.md` security, secret-handling, tenant-isolation, and audit red lines;
   - OpenAPI / migration compatibility and `t3code/` cross-repo boundaries (Origin, CORS, WebSocket, SDK copy, desktop payload guard);
   - Verification integrity (every claimed check actually ran; no skipped tests disguised as green; regression tests fail when production fix is reverted);
   - Root-cause fix quality (engineering/script/test defects fixed in code rather than papered over with prompt text alone).
4. **Verdict & revision budget**:
   - Return `approved`, `changes_requested`, or `blocked` bound to `reviewedRevision`.
   - Any post-review edit invalidates the prior `approved` verdict and requires a fresh review on the new revision (bounded by `x-opengent.maxRevisionsPerLeg: 2`).
