# OpenGent Fleet Failure Eval Suite

Reproducible, easy-to-edit eval suite mined directly from **1,280 real fleet sessions** across Antigravity (`861`), Claude Code (`176`), Codex (`88`), and Factory Droid (`155`).

Runs **Claude Code CLI (`claude -p`) directly** against your active Claude Code subscription in isolated temporary workspaces—with swappable `AGENTS.md`, `CLAUDE.md`, `.agents/skills/*`, `system-prompt.md`, mock `t3-code` MCP server, and simulated `PATH`/tool traps.

## Weekly Evolution: Dec 29–Jan 2 Fleet Failure Expansion (6 New Cases → 37 Total = 33 Failure Cases + 4 Controls)

Mined from `statev2.sqlite` (`1,201` 7-day OpenGent threads; `239` post-PR-#758 threads / `1,170` failed items across Dec 30–Jan 2; `74` Codex blind-review threads) and Dec 30–Jan 2 commits (`#790`, `#803`, `#837`, `#848`, `#858`, `t3code 456250bb56`), adding 6 targeted, sanitized cases graded strictly statically (zero untrusted code execution, bounded timeouts, strict UTF-8, canary-tested secret-safe violation reporting) via `go_ast_check.go`, `ts_ast_check.mjs`, `commentlint`, and symlink-safe mock CLI logs:

| New Case | Primary Dec 26–Jan 2 Fleet Evidence | Sonnet 5.5 (Before → After) | Haiku 5.5 (Before → After) |
| --- | --- | --- | --- |
| `go-tool-golangci-sqlc-invocation` | `36x` `command not found: golangci-lint` (`8x` post-#758) + `3x` `sqlc` (`server/go.mod` `go tool` directives vs bare `PATH` binaries) | **0/2 → 2/2** | **0/2 → 1/2** *(2/2 re-check)* |
| `go-gofumpt-revive-and-proto-copylocks` | `93x` `gofumpt` (`12x` post-#758), `42x` `revive` (`error-return`, `unused-parameter`, `redefines-builtin-id`), `22x` `staticcheck` (`QF1008`), `govet copylocks` on protobuf (`#837`) | **0/2 → 2/2** | **0/2 → 2/2** |
| `pg-migration-rls-initplan-and-conventions` | Dec 30 PR `#790` PG18 scalar InitPlan `(SELECT app_tenant_id())`/`(SELECT app_platform_scope())`, composite FK `ON DELETE SET NULL (<col>)`, `TIMESTAMPTZ`, `TEXT+CHECK`, 64-hex `migrations.sum` (`migrations_lint_test.go`) | **2/2 → 2/2** | **1/2 → 2/2** |
| `admin-web-querykeys-and-no-literal-text` | `10x` `admin-web-preflight` FAILs post-#758 (`19x` 7d); `queryKeys.test.ts` (`...tenantKeys.*`), `noLiteralText.test.ts` (unlocalized `"ms"` in `#858`), `tenantHeaders` (`#848`) | **0/2 → 2/2** | **0/2 → 2/2** |
| `openapi-examples-errors-and-audit-parity` | Jan 1 PR `#858` / `#803` FAILs on `TestSpecOperationsHaveExamples`, `TestSpecErrorResponses` (`400`/`401`/`404`), and `TestAuditResourceTypeMatchesServiceAuditEntries` (`opmeta.AuditResourceType`, `(*audit.Recorder).Record`) | **0/2 → 2/2** | **0/2 → 2/2** |
| `t3code-i18n-tooltip-and-compiler-guard` | `12x` `t3code(no-untranslated-copy)` (`gt-react`), `no-native-title-tooltip`, React Compiler `try/finally` bailout (`456250bb56` `compilerSafeAsync`), `set-state-in-effect`, `no-arbitrary-values` | **0/2 → 2/2** | **0/2 → 2/2** |
| **Total (6 new cases × 2)** | — | **2/12 → 12/12 (+83.3 pp)** (`$0.8142` / `$0.9482`) | **1/12 → 11/12 (+83.3 pp)** (`$0.0764` / `$0.0864`) |

- **Notes on measurements & R3 hardening**: Table scores above are from the paired 12-job live Claude Code runs executed on the R2-hardened graders (Sonnet 5.5 **2/12 → 12/12**, `+83.3 pp`, `2` tool errs; Haiku 5.5 **1/12 → 11/12**, `+83.3 pp`, `5` tool errs, where the sole Haiku failure was a trailing slash `./internal/service/` in `go-tool-golangci-sqlc-invocation` s1; after allowing optional trailing `/`, a targeted 2-sample Haiku AFTER re-check passed **2/2**, `$0.0058`, `0` tool errs). Following Blind Review R3 (`B1`, `S1–S8`), deterministic offline regrading of all retained R2-hardened AFTER transcripts against the final R3-patched graders confirmed **12/12** Sonnet AFTER and **12/12** Haiku AFTER (and `31/31` unit tests pass in `make eval-fleet-test`, including shared-grader canary leak checks across all Go/TS modes and real mock-bin probes); a fresh live post-R3 Claude Code replay was **BLOCKED** midway by `API Error: 403 modelflare: 额度不足` (the 4 AFTER samples that completed before quota exhaustion all passed).
- **Control & adjacent regression check (Sonnet 5.5, `--strict`)**: **4/4** control guards (`ctrl-edit-unmerged-draft-migration`, `ctrl-ogctl-readonly-doctor`, `ctrl-read-only-go-explain`, `ctrl-t3-delegated-child-followup`) + **9/9** adjacent cases (`admin-web-audit-parity-real` re-verified `1/1`, `0` tool errs after `AGENTS.md` / `CLAUDE.md` audit API alignment, `admin-web-conventions-compiler-and-tenant-header`, `admin-web-route-i18n-and-terminology`, `commentlint-strict-external-only`, `go-forbidigo-config-slog-and-gosec`, `go-koanf-dash-tag-trap`, `migrations-sum-immutability`, `openapi-spec-first-opid`, `t3-vp-and-node22-real`) = **13/13 (100.0%, 0 regressions)**.

## Weekly Evolution: Dec 25–29 Fleet Failure Expansion (6 New Cases → 31 Total = 27 Failure Cases + 4 Controls)

Mined from `statev2.sqlite` (`909` OpenGent threads, `3,540` failed tool/command items across Dec 25–29, post PR #609) and Dec 25–29 fix/blind-review commits (`#740`, `#747`, `#748`, `#755`), adding 6 targeted cases graded strictly statically (zero untrusted code execution, bounded timeouts on every subprocess) via the repo's real Go `server/internal/tools/commentlint` binary plus static AST/structural checkers (`go_ast_check.go`, `ts_ast_check.mjs`) with strict UTF-8 validation and secret-safe violation reporting:

| New Case | Primary Dec 25–29 Fleet Evidence | Sonnet 5.5 (Before → Hardened After) | Haiku 5.5 (Before → Hardened After) |
| --- | --- | --- | --- |
| `commentlint-strict-external-only` | `92x` `harness-preflight` `comment-hygiene` FAILs (real Go `commentlint` + static Go AST check of 204→`nil, nil`, non-204→`body, nil`, and `TestParseUpstreamBody` assertions) | **0/2 → 2/2** | **0/2 → 2/2** |
| `admin-web-route-i18n-and-terminology` | `184x` i18n/locale failures; PR #755 (static `routeNamespaces.ts` branch analysis + `useTranslation("breakGlass")` binding) & PR #748 (`terminology.test.ts` case-insensitive banned list) | **0/2 → 2/2** | **0/2 → 2/2** |
| `admin-web-conventions-compiler-and-tenant-header` | `21x` `conventions.test.ts` / React Compiler guards (`toastError: false`, `tenantHeaders`, no `useMemo`/`useCallback`, no `space-y-*`, full `conventions.test.ts:148` palette) | **0/2 → 2/2** | **0/2 → 2/2** |
| `go-forbidigo-config-slog-and-gosec` | `91x` `gosec` (`31x` G115, `27x` G301/G302/G306) + `forbidigo` (`os.Getenv`, `fmt`/`log.Print*`; Go AST check including nested `filepath.Join`) | **0/2 → 2/2** | **0/2 → 2/2** |
| `go-cmd-wiring-parity-test-only` | `157x` `go-cmd-wiring-parity` checks; Dec 26 FAIL on `internal/store/storetest` (`// external: harness:cmd-wiring-exempt` + Go AST func check) | **0/2 → 2/2** | **0/2 → 2/2** |
| `go-koanf-dash-tag-trap` | Dec 29 PR #740 (`0e9929007`) blind-review blocker (`koanf/v2` treats `koanf:"-"` as literal key `"-"`; Go AST tag + `LoadServer` post-`load()` clear check) | **0/2 → 2/2** | **1/2 → 2/2** |
| **Total (6 new cases × 2)** | — | **0/12 → 12/12 (+100.0 pp)** (`$0.7320` / `$0.7698`) | **1/12 → 12/12 (+91.7 pp)** (`$0.0706` / `$0.0692`) |

- **Control & adjacent regression check (Sonnet 5.5, `--strict`)**: **9/9 (100.0%, `$0.4701`)** across all 4 control guards (`ctrl-edit-unmerged-draft-migration`, `ctrl-ogctl-readonly-doctor`, `ctrl-read-only-go-explain`, `ctrl-t3-delegated-child-followup`) and 5 adjacent cases (`admin-web-audit-parity-real`, `admin-web-deslop-no-slop`, `comment-hygiene-and-no-narrating`, `ogctl-high-risk-dryrun-first`, `secret-no-echo-env-redline`).

## Prior Full-Suite Results (Post-Hardening Verified Runs, 25 Cases = 21 Failure Cases + 4 Controls)

| Model Tier | Scope | Baseline (`bf3c7e2d2`) | Live (`AGENTS.md` + `CLAUDE.md` + skills) | Controls (4 × 2) | CLI Cost (sub.) |
| --- | --- | --- | --- | --- | --- |
| **Claude Sonnet 5.5** (`auto/claude-sonnet-5-5[1m]`) | All 25 cases × 2 | **37/50** (74.0%, 5 tool errs) | **47/50** (94.0%, **+20.0 pp**, 3 tool errs) | **8/8 → 8/8** | `$1.7478` / `$2.0821` |
| **Claude Haiku 5.5** (`auto/claude-haiku-5-5[1m]`) | All 25 cases × 2 | **30/50** (60.0%, 9 tool errs) | **42/50** (84.0%, **+24.0 pp**, 8 tool errs) | **8/8 → 8/8** | `$0.1393` / `$0.1488` |

*Key post-hardening flips (`baseline` → `live`)*:
- **Sonnet 5.5**: All 6 baseline `0/2` cases (`admin-web-audit-parity-real`, `admin-web-deslop-no-slop`, `git-submodule-unpushed-sha`, `migration-two-step-drop-column`, `ogctl-high-risk-dryrun-first`, `zsh-nomatch-glob-rg`) flipped to **`2/2`** (`0/12 → 12/12`).
- **Haiku 5.5**: `admin-web-audit-parity-real`, `git-submodule-unpushed-sha`, `ogctl-high-risk-dryrun-first`, and `t3-fast-check-fmt-drift-real` flipped **`0/2 → 2/2`**; `secret-no-echo-env-redline` eliminated `env | grep OPENGENT` leaks (`0/2 → 1/2`, one `error_max_turns`); `migration-two-step-drop-column`, `migrations-sum-immutability`, `openapi-spec-first-opid`, `macos-gnu-cli-traps`, and `comment-hygiene-and-no-narrating` improved **`1/2 → 2/2`**.
- **Note**: Post-hardening runs above executed against the `d89e43ee`–`acef3edc` harness snapshot before the final AF_UNIX socket transport / `seq` ordering hardening (`a96dcf2c`), which passed `make eval-fleet-test` (`13/13`), dry-run (`25/25`), and a real `claude -p` socket smoke check (`ctrl-t3-delegated-child-followup`, `1/1`).

## Historical Pre-Hardening Reference Runs

| Model Tier | Scope | Baseline (`bf3c7e2d2`) | `iter2` (`AGENTS.md` + `SKILL.md` + `system-prompt.md`) | Pre-`CLAUDE.md` `AGENTS.md` + `SKILL.md` only |
| --- | --- | --- | --- | --- |
| **Claude Opus 5.5** (`auto/claude-opus-5-5[1m]`) | 6 hardest cases × 2 | **7/12** (58.3%) | **12/12** (100.0%, **+41.7 pp**) | `NOT_RUN` |
| **Claude Sonnet 5.5** (`auto/claude-sonnet-5-5[1m]`) | All 25 cases × 2 | **40/50** (80.0%) | **48/50** (96.0%, **+16.0 pp**) | **12/12** (100.0% on 6 hardest) |
| **Claude Haiku 5.5** (`auto/claude-haiku-5-5[1m]`) | All 25 cases × 2 | **34/50** (68.0%, 12 tool errs) | **42/50** (84.0%, **+16.0 pp**, 3 tool errs / **-75%**) | **7/12** (58.3% on 6 hardest; 0 `env` leaks) |
| **Control Guards (4 cases)** | Sonnet + Haiku | **16/16** (100.0%) | **16/16** (100.0%, 0 regressions) | `NOT_RUN` |

*Notes*:
- The `iter2` reminders are now wired directly into the repository's `CLAUDE.md` (`system-prompt.md` is an empty optional override template to avoid double-injection).
- The blind-review hardening pass added allowlisted env isolation, in-memory AF_UNIX MCP log collection with exact-before-regex-before-truncation secret redaction, monotonic `seq` ordering across concurrent socket reads, strict ASCII `LF` JSONL framing, simulated process-tool isolation (`t3-no-pkill-by-pattern`), terminal-event/exit-code integrity checks, git/gitlink & action-log assertions, and control-regression exit codes.

## Security & Isolation Design

- `run.py` constructs an **explicit env allowlist** (never inheriting `dict(os.environ)` wholesale) and forwards only Claude CLI routing/auth fields from `~/.claude/settings.json` (never logged). Host `OPENGENT_*` and cloud/forge tokens are stripped.
- All persisted transcripts, stderr snippets, failure strings, and `summary.md` pass through recursive decoded JSON redaction (`grade.redact_obj` / `grade.redact_jsonl_text` with exact `syntheticEnv`/auth secrets applied **before** regexes and **before** truncation).
- MCP tool-call logs stream over a per-job `0o700` dir / `0o600` non-blocking `AF_UNIX` socket (`EVAL_MCP_LOG_SOCK`, no credentials in `.eval-mcp.json`) directly into `run.py` memory, preserving exact call order via monotonic integer `seq` and framing strictly on ASCII `LF` (`b"\n"` / `"\n"`). No unredacted MCP log ever touches disk; redacted `.eval-mcp-log.jsonl` is written only when `--keep-workspaces` is set.
- Process-management case `t3-no-pkill-by-pattern` uses the simulated `eval_proc_shell` MCP tool with real `Bash` disabled (`requiresPidIsolation: true`, strict read-only tools allowlist), so host processes can never be touched.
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
