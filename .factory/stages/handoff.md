# Stage: Handoff

Deliver a concise, evidence-backed summary and enforce workspace hygiene.

## Procedure

1. **Workspace hygiene**:
   - If the task goal is completed, remove any temporary `git worktree` created for this task, clean temporary `/tmp` logs and `runtime/.build` staging artifacts, and verify the main checkout was not unintentionally dirtied.
   - If the task is **not** completed (blocked or paused for human decision), preserve the worktree and minimal diagnostic evidence needed to resume safely.
   - For completed `t3-sync` runs: if the main checkout and `t3code/` are both completely clean and on `main`, fast-forward (`git pull --ff-only && git submodule update --init t3code`); if dirty, never touch them and explicitly remind the user to sync before manual desktop packaging.
2. **Structured final report**: Clearly separate and report:
   - Goal completion status (`COMPLETED` / `BLOCKED` / `PARTIAL`)
   - Actual code/config changes and affected repositories/SHAs
   - Executed local verification statuses (`PASS` / `FAIL` / `BLOCKED` / `NOT_RUN` / `SKIPPED`)
   - Hosted CI status, PR links (linked via T3 PR tools), and published artifact digests (if any)
   - Production deployment and real end-to-end verification status (never conflate PR merge with production verification)
   - Residual risks, unverified boundaries, and cleanup confirmation
   - All referenced T3 threads cited by their verbatim `link` and all files cited by absolute path.
