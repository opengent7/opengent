# Stage: Triage

Classify the incoming request or automation work order before writing code.

## Procedure

1. **Identify objective & authorization**: Determine task kind (`question`, `bugfix`, `feature`, `refactor`, `self_improvement`, `upstream_sync`, `ops`) and explicit delivery scope (`read-only`, `local`, `pr`, `merge`, `publish`, `deploy`). Never assume merge/publish/deploy authorization unless explicitly granted by the user or an authorized automation contract.
2. **Inspect git & workspace state**: Check current branch, `HEAD`, `git status --short`, and `t3code/` submodule status. If unrelated uncommitted work exists in the main checkout, plan to use an isolated git worktree off `origin/main` rather than touching dirty files.
3. **Gather primary evidence first**: For bugs or operational issues, inspect logs, API responses, failing tests, or source code before forming hypotheses. Never guess user roles or system state without checking evidence.
4. **Scope impact**: Identify affected repositories (`opengent`, `t3code`), modules (`server`, `admin-web`, `sdk/*`, `runtime`, `deploy`, `.factory`), relevant runtime runbooks under `docs/runtime/`, and applicable skills under `.agents/skills/`.
5. **Define acceptance matrix & routing**:
   - Route to `handoff` if a read-only question is already fully answered or required prerequisites/permissions are missing.
   - Route to `spec` for design requests, OpenAPI/Proto/DB/SDK contract changes, security/isolation changes, cross-repo (`opengent` + `t3code`) changes, or gated self-improvement proposals.
   - Route to `implement` for clearly bounded authorized changes needing no separate spec.

## Expected Output Envelope

Produce a structured triage summary conforming to `.factory/contracts/stage-result.schema.json` (`stage: "triage"`, `kind`, `repositories`, `modules`, `risk`, `requiresSpec`, `delivery`, `acceptance`).
