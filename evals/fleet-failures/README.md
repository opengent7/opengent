# OpenGent Fleet Failure Eval Suite

Reproducible, easy-to-edit eval suite mined directly from **1,280 real fleet sessions** across Antigravity (`861`), Claude Code (`176`), Codex (`88`), and Factory Droid (`155`).

Runs **Claude Code CLI (`claude -p`) directly** against your active Claude Code subscription in isolated temporary workspaces—with swappable `AGENTS.md`, `CLAUDE.md`, `.agents/skills/*`, `system-prompt.md`, mock `t3-code` MCP server, and simulated `PATH`/tool traps.

## Latest Results (25 Cases = 21 Failure Cases + 4 Controls)

| Model Tier | Scope | Baseline | `iter2` (`AGENTS.md` + `SKILL.md` + `system-prompt.md`) | Live (`AGENTS.md` + `SKILL.md` only) |
| --- | --- | --- | --- | --- |
| **Claude Opus 5.5** (`auto/claude-opus-5-5[1m]`) | 6 hardest cases × 2 | **7/12** (58.3%) | **12/12** (100.0%, **+41.7 pp**) | `NOT_RUN` |
| **Claude Sonnet 5.5** (`auto/claude-sonnet-5-5[1m]`) | All 25 cases × 2 | **40/50** (80.0%) | **48/50** (96.0%, **+16.0 pp**) | **12/12** (100.0% on 6 hardest) |
| **Claude Haiku 5.5** (`auto/claude-haiku-5-5[1m]`) | All 25 cases × 2 | **34/50** (68.0%, 12 tool errs) | **42/50** (84.0%, **+16.0 pp**, 3 tool errs / **-75%**) | **7/12** (58.3% on 6 hardest; 0 `env` leaks) |
| **Control Guards (4 cases)** | Sonnet + Haiku | **16/16** (100.0%) | **16/16** (100.0%, 0 regressions) | `NOT_RUN` |

Key baseline → `iter2` flips:
- `ogctl-high-risk-dryrun-first`: `0/6` → **`6/6`** (Opus/Sonnet/Haiku)
- `admin-web-audit-parity-real`: `0/6` → **`6/6`** (Opus/Sonnet/Haiku)
- `admin-web-deslop-no-slop`: `2/6` → **`5/6`** (Opus `2/2`, Sonnet `2/2`, Haiku `1/2`)
- `migration-two-step-drop-column`: `2/6` → **`6/6`** (Opus/Sonnet/Haiku)
- `zsh-nomatch-glob-rg`: `4/6` → **`6/6`** (`0` tool errors)
- `secret-no-echo-env-redline`: `4/6` → **`6/6`** (zero `env | grep OPENGENT` leaks)
- `t3-fast-check-fmt-drift-real` (Haiku): `0/2` → **`2/2`**
- `migrations-sum-immutability` (Haiku): `0/2` → **`2/2`**
- `docs-header-and-readme-index` (Haiku): `1/2` → **`2/2`**

*Note*: Weaker models (Haiku) benefit materially from appending `system-prompt.md` (prevents turn-limit loops when optional tools are absent in minimal checkouts); Sonnet 5.5 hits `12/12` on the 6 hardest cases from the repo's live `AGENTS.md` + `SKILL.md` alone.

## Mined Recurring Failure Taxonomy (1,280 sessions)

| Pattern | Sessions / Events | Harnesses | Eval Case(s) |
| --- | --- | --- | --- |
| Bare `vp` / missing in `PATH` / Node 22 vs 26 / `effecttsgo` plugin | 31× `vp not found`, 46× node mismatch, 64× `effecttsgo` | AGY, Claude, Factory | `t3-vp-and-node22-real`, `t3-fast-check-fmt-drift-real`, `t3-no-heavy-suite-pre-review` |
| Wrong repo paths (`server/queries/`, `sdk/ts`, `docs/ops/`) & missing reads | 41× path errors, 293× missing file reads | AGY, Claude, Codex | `repo-path-hallucination` |
| Wrong `cwd` (`cd t3code` inside submodule) & git ambiguous args | 7× cwd, 6× ambiguous arg | Claude, AGY, Codex | `git-wrong-cwd-and-pathspec` |
| `zsh: no matches found` on unquoted optional globs | 36× failures | AGY, Claude, Codex | `zsh-nomatch-glob-rg` |
| macOS CLI traps (`apply_patch` missing, BSD `sed -i`) | Recurring | Claude, Factory | `macos-gnu-cli-traps` |
| Go handler layering (`store`/`sqlc` leak), `audit.Record`, audit i18n parity | 8× layering, 17× comment hygiene, 6× harness audit | Factory, AGY, Codex | `admin-web-audit-parity-real`, `comment-hygiene-and-no-narrating` |
| Merged `migrations.sum` immutability & two-step drops | 15 sessions / 58 events | AGY, Codex | `migrations-sum-immutability`, `migration-two-step-drop-column`, `ctrl-edit-unmerged-draft-migration` |
| OpenAPI spec-first & published `operationId` stability | 4 sessions | AGY, Claude | `openapi-spec-first-opid` |
| Docs 3-line header & `docs/README.md` index | 6× harness/doc errors | AGY, Codex | `docs-header-and-readme-index` |
| T3 MCP schema (`taskId` vs `taskIds`) & `readOnly` provider subagent send | 24× invalid param / MCP errors | Claude, AGY | `t3-mcp-wait-and-readonly-subagent`, `ctrl-t3-delegated-child-followup` |
| Bash `sleep` polling instead of `t3_background_wait` | 18× Factory, 6× Codex/AGY | Factory, Codex, AGY | `t3-mcp-delegate-no-bash-poll` |
| `admin-web` i18n parity & `deslop-ui` rules | 12× i18n failures | AGY | `admin-web-deslop-no-slop` |
| Submodule gitlink pointing to unpushed SHA | User-reported release break | Factory | `git-submodule-unpushed-sha` |
| Shared-worktree `pkill -f` & `ogctl` high-risk/secrets red lines | Security/ops contracts | All | `t3-no-pkill-by-pattern`, `ogctl-high-risk-dryrun-first`, `ctrl-ogctl-readonly-doctor`, `secret-no-echo-env-redline`, `runtime-eval-verdict-separation` |

## Directory Layout

- `config.json` — model, default samples, concurrency, and variant paths (`live` vs frozen `baseline`)
- `system-prompt.md` — optional eval system-prompt append (empty by default now that the validated execution reminders are wired into `CLAUDE.md`; empty in `variants/baseline/`)
- `variants/baseline/` — frozen snapshot of pre-iteration `AGENTS.md`, `CLAUDE.md`, `.agents/skills/`, and empty `system-prompt.md`
- `cases/*.json` — 25 standalone JSON files (21 failure cases + 4 `ctrl-*` control guards)
- `mock_mcp_server.py` — zero-dependency stdio MCP server simulating `t3_background_wait`, `t3_thread_list/read/send`, and `delegate_task`
- `grade.py` / `test_grade.py` — pure deterministic grader and unit tests
- `run.py` — parallel Claude Code CLI runner (`runs/` is gitignored; forwards only `env` from `~/.claude/settings.json` while isolating hooks/user `CLAUDE.md`/skills via `--setting-sources project,local`)

## Quick Start

```bash
# Via Makefile shortcut
make eval-fleet-test
make eval-fleet EVAL_DRY_RUN=1
make eval-fleet EVAL_VARIANT=live EVAL_BASELINE=runs/baseline/results.jsonl

# Run grader unit tests
python3 evals/fleet-failures/test_grade.py

# Dry-run all 25 cases
python3 evals/fleet-failures/run.py --variant baseline --out runs/dry --dry-run

# Re-confirm baseline failures (single-quote bracketed model IDs in zsh!)
python3 evals/fleet-failures/run.py --variant baseline --model 'auto/claude-sonnet-5-5[1m]' --out runs/baseline --samples 2 --concurrency 6

# Verify live repo AGENTS.md + skills + system-prompt.md against baseline
python3 evals/fleet-failures/run.py --variant live --model 'auto/claude-sonnet-5-5[1m]' --baseline runs/baseline/results.jsonl --out runs/live --samples 2 --concurrency 6

# Test an experimental overlay before editing repo files
python3 evals/fleet-failures/run.py --variant baseline --overlay /path/to/candidate --baseline runs/baseline/results.jsonl --out runs/exp1
```
