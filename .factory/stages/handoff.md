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
- Residual-work inventory separating: (1) unclosed scope/report items, (2) uncommitted/unmerged git or submodule state (with verified merge-ancestry or diff proof before flagging leftover worktrees/stashes), (3) unverified live boundaries, and (4) items awaiting human decision, plus workspace cleanup confirmation (`workspaceCleaned`)
- Verbatim T3 `link` strings for referenced threads and absolute paths for cited files

## Acceptance & Workspace Hygiene Criteria
- **When `outcome: "completed"` or `"no_changes"`**: remove temporary `git worktree`s created for this task, clean temporary `/tmp` logs and `runtime/.build` staging artifacts, confirm the main checkout was not unintentionally dirtied, and record `workspaceCleaned: true`. For completed `t3-sync` runs:
  - Always run `git fetch origin` first so all overlap checks and fast-forward operations target the exact same `origin/main` ref.
  - If main checkout is on `main` and both main checkout and `t3code/` are completely clean (with `t3code/` on `main` or detached clean), fast-forward directly (`git merge --ff-only origin/main && git submodule update --init t3code`); if `t3code/` is on a non-`main` feature branch (even when clean), leave the checkout untouched rather than detaching `t3code/`.
  - If main checkout is on a named branch other than `main`, safely advance the local `main` ref via `git fetch origin main:main` without disturbing the active branch; if main checkout is detached HEAD, leave it untouched.
  - If main checkout is on `main` with unrelated dirty or untracked files: enumerate the complete local dirty + untracked path inventory via `git status --porcelain=v1` (or the normalized union of `git diff --name-only`, `git diff --cached --name-only`, and `git ls-files --others --exclude-standard`) and compare it against `git diff --name-only --no-renames HEAD..origin/main` (excluding the `t3code` gitlink path from the outer comparison when `t3code` is in that diff, delegating it to the nested check below). If `t3code` is in `HEAD..origin/main`, resolve `<target-gitlink>` via `git rev-parse origin/main:t3code`, verify `t3code/` is on `main` (never a non-`main` feature branch) or clean detached, verify zero unpushed commits ahead of `<target-gitlink>` (`git -C t3code merge-base --is-ancestor HEAD <target-gitlink>`), and verify zero overlap between `git -C t3code status --porcelain=v1` dirty/untracked paths and `git -C t3code diff --name-only --no-renames HEAD..<target-gitlink>`. Only when both checks verify zero overlap, fast-forward non-destructively (`git merge --ff-only origin/main`, then `git -C t3code fetch origin && git -C t3code merge --ff-only <target-gitlink>` if `t3code/` is on `main`, or `git -C t3code checkout <target-gitlink>` if clean detached). If any path overlaps, conflicts, `t3code/` is on a non-`main` branch, or `t3code/` has unpushed commits, leave the checkout untouched and remind the user to sync manually before desktop packaging.
- **When `outcome: "blocked"` (including partial completion)**: preserve the worktree and minimal diagnostic evidence needed to resume safely (`workspaceCleaned: false`).
