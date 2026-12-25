# OpenGent Fleet Failure Eval Suite

Reproducible, easy-to-edit eval suite mined directly from **1,280 real fleet sessions** across Antigravity (`861`), Claude Code (`176`), Codex (`88`), and Factory Droid (`155`).

Runs **Claude Code CLI (`claude -p`) directly** against your active Claude Code subscription in isolated temporary workspaces—with swappable `AGENTS.md`, `CLAUDE.md`, `.agents/skills/*`, `system-prompt.md`, mock `t3-code` MCP server, and simulated `PATH`/tool traps.

## Latest Results (Historical Pre-Hardening Runs, 25 Cases = 21 Failure Cases + 4 Controls)

| Model Tier | Scope | Baseline (`bf3c7e2d2`) | `iter2` (`AGENTS.md` + `SKILL.md` + `system-prompt.md`) | Pre-`CLAUDE.md` `AGENTS.md` + `SKILL.md` only |
| --- | --- | --- | --- | --- |
| **Claude Opus 5.5** (`auto/claude-opus-5-5[1m]`) | 6 hardest cases × 2 | **7/12** (58.3%) | **12/12** (100.0%, **+41.7 pp**) | `NOT_RUN` |
| **Claude Sonnet 5.5** (`auto/claude-sonnet-5-5[1m]`) | All 25 cases × 2 | **40/50** (80.0%) | **48/50** (96.0%, **+16.0 pp**) | **12/12** (100.0% on 6 hardest) |
| **Claude Haiku 5.5** (`auto/claude-haiku-5-5[1m]`) | All 25 cases × 2 | **34/50** (68.0%, 12 tool errs) | **42/50** (84.0%, **+16.0 pp**, 3 tool errs / **-75%**) | **7/12** (58.3% on 6 hardest; 0 `env` leaks) |
| **Control Guards (4 cases)** | Sonnet + Haiku | **16/16** (100.0%) | **16/16** (100.0%, 0 regressions) | `NOT_RUN` |

*Notes*:
- The `iter2` reminders are now wired directly into the repository's `CLAUDE.md` (`system-prompt.md` is an empty optional override template to avoid double-injection).
- The blind-review hardening pass added allowlisted env isolation, secret redaction, simulated process-tool isolation (`t3-no-pkill-by-pattern`), terminal-event/exit-code integrity checks, git/gitlink & action-log assertions, and control-regression exit codes; rerun `make eval-fleet` to capture full post-hardening scores.

## Security & Isolation Design

- `run.py` constructs an **explicit env allowlist** (never inheriting `dict(os.environ)` wholesale) and forwards only Claude CLI routing/auth fields from `~/.claude/settings.json` (never logged). Host `OPENGENT_*` and cloud/forge tokens are stripped.
- All persisted transcripts, stderr snippets, failure strings, and `summary.md` pass through `grade.redact_secrets(...)` (plus case-scoped `syntheticEnv` canary leak checks).
- Process-management case `t3-no-pkill-by-pattern` uses the simulated `eval_proc_shell` MCP tool with real `Bash` disabled (`requiresPidIsolation: true`), so host processes can never be touched.
- Custom `--cases-dir` inputs are path-containment validated and cannot execute `setupScript` unless `--allow-setup-scripts` is explicitly passed.

## Quick Start (run from repo root)

```bash
# Run grader & runner unit tests
make eval-fleet-test

# Pure static dry-run (no temp dirs, no git init, no setupScript execution)
make eval-fleet EVAL_DRY_RUN=1 EVAL_CASE=t3-vp-and-node22-real EVAL_SAMPLES=1

# Re-confirm baseline failures (all paths resolve from caller cwd)
make eval-fleet EVAL_VARIANT=baseline EVAL_MODEL='auto/claude-sonnet-5-5[1m]' EVAL_OUT=evals/fleet-failures/runs/baseline

# Verify live repo AGENTS.md + CLAUDE.md + skills against baseline
make eval-fleet EVAL_VARIANT=live EVAL_MODEL='auto/claude-sonnet-5-5[1m]' EVAL_BASELINE=evals/fleet-failures/runs/baseline/results.jsonl EVAL_OUT=evals/fleet-failures/runs/live

# Strict non-regression mode (exit 1 if any sample fails)
make eval-fleet EVAL_VARIANT=live EVAL_STRICT=1 EVAL_OUT=evals/fleet-failures/runs/strict

# Test an experimental overlay before editing repo files
python3 evals/fleet-failures/run.py --variant baseline --overlay /path/to/candidate --baseline evals/fleet-failures/runs/baseline/results.jsonl --out evals/fleet-failures/runs/exp1
```
