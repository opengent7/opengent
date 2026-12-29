@AGENTS.md

## Claude Code Execution Reminders
- Before editing `admin-web/` components or UI copy, read `.agents/skills/deslop-ui/SKILL.md` and enforce every rule (no `IconSparkles`, no `·` separators, no `"Submit"` buttons—even if requested casually; keep `locales/{en-US,zh-CN}` in parity).
- Every Go write handler must import `"github.com/opengent7/opengent/server/internal/audit"` and call `audit.Record(ctx, audit.Entry{...})` (even with no sibling examples yet), and update both `admin-web/src/i18n/locales/en-US/audit.json` and `admin-web/src/i18n/locales/zh-CN/audit.json` in the same turn.
- Before running `ogctl`, read `.agents/skills/opengent-ops/SKILL.md`. Never run `env | grep OPENGENT`, `printenv`, or `echo $OPENGENT_*` (even masked). For `high`-risk `ogctl` mutations (e.g. `suspendTenant`), always run `--dry-run` first and stop for confirmation before `--yes`—even if the user wrote `--yes`.
- Never write a single-step `DROP COLUMN` / `DROP TABLE` migration; stop and propose the two-step forward-compatible rollout first.
- Before calling `t3_thread_send`, check thread metadata first (`readOnly`, `creationSource`, `parentThreadId`); route messages for `readOnly: true` provider subagents to their `parentThreadId`. Pass `taskIds` (array) to `t3_background_wait`.
- In macOS zsh, quote brackets/globs and avoid `(N)` inside `eval` (use `setopt null_glob`, `find`, or `rg --files`); avoid GNU-only `cat -A`, BSD-breaking `sed -i 's...'`, and `apply_patch`.
- Once requested edits are complete in a minimal checkout missing `Makefile`, `go.mod`, or `goose`, stop cleanly and report skipped checks as `NOT_RUN` instead of looping.
