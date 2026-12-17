# Stage: Triage

## Goal
Establish the exact objective, primary evidence, affected scope, explicit authorization boundary, and verifiable acceptance criteria before editing code.

## Deliverables
A structured triage summary conforming to `.factory/contracts/stage-result.schema.json` containing:
- `stage: "triage"`, `kind` (`question`, `bugfix`, `feature`, `refactor`, `self_improvement`, `upstream_sync`, `ops`)
- Affected `repositories` (`opengent`, `t3code`), `modules` (`server`, `admin-web`, `sdk/*`, `runtime`, `deploy`, `.factory`), relevant runbooks (`docs/runtime/`), and skills (`.agents/skills/`)
- `risk`, `requiresSpec`, explicit `delivery` scope (`read-only`, `local`, `pr`, `merge`, `publish`, `deploy`), and measurable `acceptance` matrix

## Hard Boundaries
- Never assume `merge`, `publish`, or `deploy` authorization unless explicitly granted by the user or an authorized automation contract.
- Inspect primary evidence (git status/HEAD/`t3code` submodule state, logs, HTTP responses, failing tests, or source code) before forming hypotheses—never guess roles or runtime state.
- If unrelated uncommitted edits exist in the main checkout, plan isolated git worktree execution off `origin/main` rather than touching dirty files.

## Routing Criteria
- **→ `handoff`**: Read-only question is fully answered with evidence, or required prerequisites/authorization are missing.
- **→ `spec`**: Design request, OpenAPI/Proto/DB/SDK contract change, security/isolation change, cross-repo (`opengent` + `t3code`) change, or gated self-improvement proposal.
- **→ `implement`**: Clearly bounded authorized change with verifiable acceptance criteria needing no separate spec.
