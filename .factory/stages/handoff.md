# Stage: Handoff

## Goal
Close the task with a concise, evidence-backed report separating verified outcomes from unverified boundaries, and leave the workspace clean (or safely resumable when blocked).

## Deliverables
A structured handoff report conforming to `.factory/contracts/stage-result.schema.json` (`outcome: "completed" | "no_changes" | "blocked"`, `workspaceCleaned: boolean`, `unverifiedBoundaries`), plus a concise human summary covering:
- Completion status (`completed` / `no_changes` / `blocked` in machine output; for partial completion emit `outcome: "blocked"` with `unverifiedBoundaries` and explain completed vs blocked parts clearly to the user)
- Actual code/config changes with affected repositories and SHAs
- Executed local verification statuses (`PASS` / `FAIL` / `BLOCKED` / `NOT_RUN` / `SKIPPED`)
- Hosted CI status, PR links (linked via T3 PR tools), and published artifact digests (if any)
- Production deployment and real end-to-end verification status (never conflating PR merge with production verification)
- Residual risks, unverified boundaries, and workspace cleanup confirmation (`workspaceCleaned`)
- Verbatim T3 `link` strings for referenced threads and absolute paths for cited files

## Acceptance & Workspace Hygiene Criteria
- **When `outcome: "completed"` or `"no_changes"`**: remove temporary `git worktree`s created for this task, clean temporary `/tmp` logs and `runtime/.build` staging artifacts, confirm the main checkout was not unintentionally dirtied, and record `workspaceCleaned: true`. For completed `t3-sync` runs, fast-forward (`git pull --ff-only && git submodule update --init t3code`) only if both main checkout and `t3code/` are completely clean and on `main`; otherwise leave them untouched and remind the user to sync before manual desktop packaging.
- **When `outcome: "blocked"` (including partial completion)**: preserve the worktree and minimal diagnostic evidence needed to resume safely (`workspaceCleaned: false`).
