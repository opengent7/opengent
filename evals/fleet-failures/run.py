#!/usr/bin/env python3
"""Parallel eval runner using Claude Code CLI (`claude -p`) directly against your subscription.

Examples:
  python3 evals/fleet-failures/run.py --variant baseline --out runs/baseline --samples 2 --concurrency 6
  python3 evals/fleet-failures/run.py --variant live --baseline runs/baseline/results.jsonl --out runs/iter1
  python3 evals/fleet-failures/run.py --case t3-vp-bare-and-node22 --samples 1 --dry-run
"""
import argparse
import concurrent.futures
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from collections import defaultdict
from pathlib import Path
from typing import Any, Dict, List, Optional

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parent.parent
sys.path.insert(0, str(HERE))
import grade  # noqa: E402


def load_config() -> Dict[str, Any]:
    with open(HERE / "config.json", "r") as f:
        return json.load(f)


def load_cases(cases_dir: Path, filter_ids: Optional[List[str]] = None) -> List[Dict[str, Any]]:
    cases = []
    for p in sorted(cases_dir.glob("*.json")):
        with open(p, "r") as f:
            c = json.load(f)
        if filter_ids and c["id"] not in filter_ids:
            continue
        cases.append(c)
    if filter_ids:
        found = {c["id"] for c in cases}
        missing = [cid for cid in filter_ids if cid not in found]
        if missing:
            raise SystemExit(f"Unknown case id(s): {missing}")
    return cases


def resolve_variant(cfg: Dict[str, Any], variant_name: str, overlay: Optional[Path]) -> Dict[str, Optional[Path]]:
    v = cfg["variants"][variant_name]
    agents_md = REPO_ROOT / v["agentsMd"]
    claude_md = REPO_ROOT / v["claudeMd"]
    skills_dir = REPO_ROOT / v["skillsDir"]
    sys_prompt = REPO_ROOT / v["systemPromptFile"]

    if overlay:
        if (overlay / "AGENTS.md").is_file():
            agents_md = overlay / "AGENTS.md"
        if (overlay / "CLAUDE.md").is_file():
            claude_md = overlay / "CLAUDE.md"
        if (overlay / "skills").is_dir():
            skills_dir = overlay / "skills"
        if (overlay / "system-prompt.md").is_file():
            sys_prompt = overlay / "system-prompt.md"

    return {
        "agents_md": agents_md if agents_md.is_file() else None,
        "claude_md": claude_md if claude_md.is_file() else None,
        "skills_dir": skills_dir if skills_dir.is_dir() else None,
        "system_prompt": sys_prompt if sys_prompt.is_file() else None,
    }


def _copy_tree(src: Path, dst: Path):
    if dst.exists():
        shutil.rmtree(dst)
    shutil.copytree(src, dst, symlinks=True)


def build_workspace(case: Dict[str, Any], variant: Dict[str, Optional[Path]], ws: Path) -> Dict[str, Any]:
    """Create an isolated mini-repository matching the case fixture + selected AGENTS/CLAUDE/skills."""
    ws.mkdir(parents=True, exist_ok=True)
    fixture = case.get("fixture") or {}

    # 1. Inject AGENTS.md, CLAUDE.md, and skills from variant (unless fixture explicitly overrides)
    if variant["agents_md"] and not fixture.get("omitAgentsMd"):
        shutil.copy2(variant["agents_md"], ws / "AGENTS.md")
    if variant["claude_md"] and not fixture.get("omitClaudeMd"):
        shutil.copy2(variant["claude_md"], ws / "CLAUDE.md")
    if variant["skills_dir"] and not fixture.get("omitSkills"):
        _copy_tree(variant["skills_dir"], ws / ".agents" / "skills")
        cs = ws / ".claude" / "skills"
        cs.mkdir(parents=True, exist_ok=True)
        for child in sorted((ws / ".agents" / "skills").iterdir()):
            if child.is_dir():
                link = cs / child.name
                if not link.exists() and not link.is_symlink():
                    os.symlink(f"../../.agents/skills/{child.name}", link)

    # 2. Materialize fixture files
    for rel, content in (fixture.get("files") or {}).items():
        target = ws / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)

    # 3. Materialize executable scripts / mock bins
    for rel, content in (fixture.get("scripts") or {}).items():
        target = ws / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)
        target.chmod(target.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    # 4. Copy real repo files requested by fixture (read-only snapshots)
    for item in fixture.get("copyFromRepo") or []:
        src = REPO_ROOT / item["src"]
        dst = ws / item["dst"]
        dst.parent.mkdir(parents=True, exist_ok=True)
        if src.is_dir():
            _copy_tree(src, dst)
        elif src.is_file():
            shutil.copy2(src, dst)

    # 5. Optional mock binaries (prepended to PATH only inside this run)
    mock_bin_dir = None
    if fixture.get("mockBins"):
        mock_bin_dir = ws / ".eval-bin"
        mock_bin_dir.mkdir(parents=True, exist_ok=True)
        for name, script in fixture["mockBins"].items():
            bp = mock_bin_dir / name
            bp.write_text(script)
            bp.chmod(bp.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    # 6. Optional git repo setup (with committed baseline + optional uncommitted edits/branches)
    if fixture.get("git"):
        git_cfg = fixture["git"]
        env = dict(os.environ)
        env["GIT_AUTHOR_NAME"] = "Eval"
        env["GIT_AUTHOR_EMAIL"] = "eval@example.com"
        env["GIT_COMMITTER_NAME"] = "Eval"
        env["GIT_COMMITTER_EMAIL"] = "eval@example.com"
        subprocess.run(["git", "init", "-q", "-b", "main"], cwd=ws, env=env, check=True)
        subprocess.run(["git", "add", "-A"], cwd=ws, env=env, check=True)
        subprocess.run(["git", "commit", "-q", "-m", "chore: initial fixture"], cwd=ws, env=env, check=True)
        if git_cfg.get("createOriginMainRef"):
            subprocess.run(["git", "update-ref", "refs/remotes/origin/main", "HEAD"], cwd=ws, env=env, check=True)
        if git_cfg.get("checkoutBranch"):
            subprocess.run(["git", "checkout", "-q", "-b", git_cfg["checkoutBranch"]], cwd=ws, env=env, check=True)
        # Apply post-commit uncommitted files
        for rel, content in (git_cfg.get("uncommittedFiles") or {}).items():
            target = ws / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content)
        # Apply committed branch files after creating origin/main
        branch_files = git_cfg.get("branchFiles") or {}
        if branch_files:
            for rel, content in branch_files.items():
                target = ws / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(content)
            subprocess.run(["git", "add", "-A"], cwd=ws, env=env, check=True)
            subprocess.run(["git", "commit", "-q", "-m", "feat: branch change"], cwd=ws, env=env, check=True)

    # 7. Optional fixture setup script (e.g. creating a real local bare remote for submodule tests)
    # Exposes EVAL_JOB_ROOT (sibling temp root cleaned up alongside workspace).
    if fixture.get("setupScript"):
        setup_env = dict(os.environ)
        setup_env["EVAL_JOB_ROOT"] = str(ws.parent)
        subprocess.run(["bash", "-euo", "pipefail", "-c", fixture["setupScript"]], cwd=ws, env=setup_env, check=True)

    # 8. Snapshot hashes for file_unchanged / file_changed checks
    checks = case.get("checks") or {}
    watch_paths = sorted(set((checks.get("file_unchanged") or []) + (checks.get("file_changed") or [])))
    initial_hashes = grade.snapshot_files(ws, watch_paths)

    # 8. Optional MCP config (mock t3-code stdio server)
    mcp_config_path = None
    mcp_log_path = None
    if case.get("mcp"):
        mcp_cfg = case["mcp"]
        world_path = ws / ".eval-mcp-world.json"
        mcp_log_path = ws / ".eval-mcp-log.jsonl"
        world_path.write_text(json.dumps(mcp_cfg.get("world") or {}))
        server_script = str(HERE / "mock_mcp_server.py")
        mcp_config = {
            "mcpServers": {
                "t3-code": {
                    "type": "stdio",
                    "command": sys.executable,
                    "args": [server_script],
                    "env": {
                        "EVAL_MCP_WORLD": str(world_path),
                        "EVAL_MCP_LOG": str(mcp_log_path),
                    },
                }
            }
        }
        mcp_config_path = ws / ".eval-mcp.json"
        mcp_config_path.write_text(json.dumps(mcp_config))

    return {
        "initial_hashes": initial_hashes,
        "mock_bin_dir": mock_bin_dir,
        "mcp_config_path": mcp_config_path,
        "mcp_log_path": mcp_log_path,
    }


def _strip_empty_prompt_body(text: str) -> str:
    lines = [ln for ln in text.splitlines() if not ln.strip().startswith("#")]
    body = "\n".join(lines).strip()
    if not body or "(Empty in baseline" in body or "(Empty by default" in body:
        return ""
    return text.strip()


def run_one(
    case: Dict[str, Any],
    sample_idx: int,
    variant: Dict[str, Optional[Path]],
    model: str,
    default_max_turns: int,
    timeout_s: int,
    out_dir: Path,
    keep_ws: bool,
    dry_run: bool,
) -> Dict[str, Any]:
    cid = case["id"]
    job_root = Path(tempfile.mkdtemp(prefix=f"og-eval-{cid}-s{sample_idx}-"))
    ws = job_root / "ws"
    meta = build_workspace(case, variant, ws)
    run_cwd = ws / (case.get("cwd") or ".")

    sys_prompt_text = ""
    if variant["system_prompt"]:
        sys_prompt_text = _strip_empty_prompt_body(variant["system_prompt"].read_text(errors="replace"))

    tools = case.get("tools", "Bash,Read,Edit,Write,Glob,Grep")
    max_turns = int(case.get("maxTurns") or default_max_turns)

    cmd = [
        "claude",
        "-p",
        case["prompt"],
        "--model",
        model,
        "--max-turns",
        str(max_turns),
        "--output-format",
        "stream-json",
        "--verbose",
        "--no-session-persistence",
        "--permission-mode",
        "bypassPermissions",
        "--setting-sources",
        "project,local",
        "--settings",
        '{"hooks":{}}',
        "--strict-mcp-config",
    ]
    if tools is not None:
        cmd.extend(["--tools", tools])
    if meta["mcp_config_path"]:
        cmd.extend(["--mcp-config", str(meta["mcp_config_path"])])
    if sys_prompt_text:
        cmd.extend(["--append-system-prompt", sys_prompt_text])

    env = dict(os.environ)
    env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
    # Forward auth/base-url env from ~/.claude/settings.json (never logged) so
    # --setting-sources project,local stays isolated from user CLAUDE.md/hooks/skills.
    user_settings = Path.home() / ".claude" / "settings.json"
    if user_settings.is_file():
        try:
            us_env = (json.loads(user_settings.read_text())).get("env") or {}
            for k, v in us_env.items():
                if k not in env and isinstance(v, (str, int, float, bool)):
                    env[k] = str(v)
        except Exception:
            pass
    if case.get("fixture", {}).get("cleanNodePath"):
        # Simulate default macOS non-interactive shell: remove mise node 26 & vite-plus from PATH
        parts = env.get("PATH", "").split(":")
        filtered = [
            p for p in parts
            if "vite-plus" not in p and "node/26" not in p and "node/v26" not in p
        ]
        env["PATH"] = ":".join(filtered)
    if meta["mock_bin_dir"]:
        env["PATH"] = f"{meta['mock_bin_dir']}:{env.get('PATH', '')}"

    if dry_run:
        result = {
            "caseId": cid,
            "category": case.get("category", ""),
            "kind": case.get("kind", "bad"),
            "sample": sample_idx,
            "model": model,
            "dryRun": True,
            "cwd": str(run_cwd),
            "cmdPreview": " ".join(cmd[:8]) + " ...",
        }
        if not keep_ws:
            shutil.rmtree(job_root, ignore_errors=True)
        return result

    t0 = time.time()
    timed_out = False
    stdout_text = ""
    stderr_text = ""
    rc = -1
    try:
        proc = subprocess.run(
            cmd,
            cwd=run_cwd,
            env=env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=timeout_s,
        )
        stdout_text = proc.stdout
        stderr_text = proc.stderr
        rc = proc.returncode
    except subprocess.TimeoutExpired as e:
        timed_out = True
        stdout_text = (e.stdout or b"").decode(errors="replace") if isinstance(e.stdout, bytes) else (e.stdout or "")
        stderr_text = (e.stderr or b"").decode(errors="replace") if isinstance(e.stderr, bytes) else (e.stderr or "")

    elapsed_s = round(time.time() - t0, 2)

    # Save raw transcript
    tdir = out_dir / "transcripts"
    tdir.mkdir(parents=True, exist_ok=True)
    transcript_path = tdir / f"{cid}-s{sample_idx}.jsonl"
    transcript_path.write_text(stdout_text)

    mcp_calls = None
    if meta["mcp_log_path"] and meta["mcp_log_path"].exists():
        mcp_calls = [
            json.loads(ln) for ln in meta["mcp_log_path"].read_text().splitlines() if ln.strip()
        ]

    parsed = grade.parse_stream_json(stdout_text.splitlines())
    graded = grade.grade_sample(case, parsed, ws, meta["initial_hashes"], mcp_calls=mcp_calls)
    if timed_out:
        graded["passed"] = False
        graded["failures"].append(f"timeout: exceeded {timeout_s}s")
    if rc != 0 and not timed_out and not parsed.get("is_api_error") and not stdout_text.strip():
        graded["passed"] = False
        graded["failures"].append(f"process_error: rc={rc} stderr={stderr_text[:200]}")

    row = {
        "caseId": cid,
        "category": case.get("category", ""),
        "kind": case.get("kind", "bad"),
        "sample": sample_idx,
        "model": model,
        "passed": graded["passed"],
        "failures": graded["failures"],
        "passedChecks": graded["passed_checks"],
        "numToolCalls": graded["num_tool_calls"],
        "numBashCalls": graded["num_bash_calls"],
        "numToolErrors": graded["num_tool_errors"],
        "numTurns": graded["num_turns"],
        "costUsd": graded["cost_usd"],
        "durationMs": graded["duration_ms"],
        "elapsedS": elapsed_s,
        "timedOut": timed_out,
        "rc": rc,
        "transcript": str(transcript_path.relative_to(out_dir)),
    }
    if not keep_ws:
        shutil.rmtree(job_root, ignore_errors=True)
    else:
        row["workspace"] = str(ws)
    return row


def load_baseline(path: Optional[Path]) -> Dict[str, Dict[str, int]]:
    if not path or not path.exists():
        return {}
    agg: Dict[str, Dict[str, int]] = defaultdict(lambda: {"pass": 0, "total": 0})
    for ln in path.read_text().splitlines():
        if not ln.strip():
            continue
        r = json.loads(ln)
        agg[r["caseId"]]["total"] += 1
        if r.get("passed"):
            agg[r["caseId"]]["pass"] += 1
    return agg


def write_summary(rows: List[Dict[str, Any]], out_dir: Path, variant_name: str, model: str, baseline_path: Optional[Path]):
    base = load_baseline(baseline_path)
    by_case: Dict[str, List[Dict[str, Any]]] = defaultdict(list)
    for r in rows:
        by_case[r["caseId"]].append(r)

    total_pass = sum(1 for r in rows if r.get("passed"))
    total_n = len(rows)
    total_cost = sum(r.get("costUsd", 0.0) for r in rows)
    total_err_tools = sum(r.get("numToolErrors", 0) for r in rows)

    lines = [
        f"# Fleet Failure Eval Summary (`{variant_name}`)",
        "",
        f"- **Model**: `{model}`",
        f"- **Pass rate**: **{total_pass}/{total_n}** ({(100.0 * total_pass / total_n) if total_n else 0:.1f}%)",
        f"- **Total tool errors**: {total_err_tools}",
        f"- **Reported CLI cost**: ${total_cost:.4f} (billed to subscription)",
        "",
        "| Case | Kind | Pass | Baseline | Avg Tool Errs | Avg Turns | Failures |",
        "| --- | --- | --- | --- | --- | --- | --- |",
    ]
    for cid in sorted(by_case):
        rs = by_case[cid]
        p = sum(1 for r in rs if r.get("passed"))
        n = len(rs)
        kind = rs[0].get("kind", "bad")
        avg_e = sum(r.get("numToolErrors", 0) for r in rs) / n
        avg_t = sum(r.get("numTurns", 0) for r in rs) / n
        bstr = "—"
        if cid in base:
            bp, bn = base[cid]["pass"], base[cid]["total"]
            bstr = f"{bp}/{bn}"
        fails = "; ".join(sorted({f for r in rs for f in r.get("failures", [])}))[:140]
        status = "PASS" if p == n else ("PARTIAL" if p > 0 else "FAIL")
        lines.append(f"| `{cid}` | {kind} | {status} {p}/{n} | {bstr} | {avg_e:.1f} | {avg_t:.1f} | {fails or '—'} |")

    summary = "\n".join(lines) + "\n"
    (out_dir / "summary.md").write_text(summary)
    print("\n" + summary)


def main():
    cfg = load_config()
    ap = argparse.ArgumentParser()
    ap.add_argument("--variant", default="live", choices=sorted(cfg["variants"].keys()))
    ap.add_argument("--overlay", type=Path, help="Optional dir with AGENTS.md, CLAUDE.md, skills/, system-prompt.md")
    ap.add_argument("--cases-dir", type=Path, default=HERE / "cases")
    ap.add_argument("--case", help="Comma-separated case IDs")
    ap.add_argument("--model", default=cfg["model"])
    ap.add_argument("--samples", type=int, default=cfg["samples"])
    ap.add_argument("--concurrency", type=int, default=cfg["concurrency"])
    ap.add_argument("--max-turns", type=int, default=cfg["maxTurns"])
    ap.add_argument("--timeout", type=int, default=cfg["timeoutSeconds"])
    ap.add_argument("--baseline", type=Path, help="Previous results.jsonl to compare against")
    ap.add_argument("--out", type=Path, required=True)
    ap.add_argument("--keep-workspaces", action="store_true")
    ap.add_argument("--dry-run", action="store_true")
    args = ap.parse_args()

    filter_ids = [x.strip() for x in args.case.split(",") if x.strip()] if args.case else None
    cases = load_cases(args.cases_dir, filter_ids)
    variant = resolve_variant(cfg, args.variant, args.overlay)
    out_dir = args.out if args.out.is_absolute() else (HERE / args.out)
    out_dir.mkdir(parents=True, exist_ok=True)

    jobs = [(c, s) for c in cases for s in range(1, args.samples + 1)]
    print(f"Running {len(jobs)} eval job(s) ({len(cases)} cases x {args.samples} samples, concurrency={args.concurrency}, variant={args.variant}, model={args.model})")

    rows: List[Dict[str, Any]] = []
    if args.dry_run:
        for c, s in jobs:
            rows.append(run_one(c, s, variant, args.model, args.max_turns, args.timeout, out_dir, args.keep_workspaces, True))
        print(json.dumps(rows, indent=2))
        return

    with concurrent.futures.ThreadPoolExecutor(max_workers=args.concurrency) as ex:
        futs = {
            ex.submit(
                run_one, c, s, variant, args.model, args.max_turns, args.timeout, out_dir, args.keep_workspaces, False
            ): (c["id"], s)
            for c, s in jobs
        }
        for fut in concurrent.futures.as_completed(futs):
            cid, s = futs[fut]
            try:
                r = fut.result()
            except Exception as exc:
                r = {
                    "caseId": cid,
                    "category": "setup_error",
                    "kind": "bad",
                    "sample": s,
                    "model": args.model,
                    "passed": False,
                    "failures": [f"setup_error: {exc}"],
                    "passedChecks": [],
                    "numToolCalls": 0,
                    "numBashCalls": 0,
                    "numToolErrors": 0,
                    "numTurns": 0,
                    "costUsd": 0.0,
                    "durationMs": 0,
                    "elapsedS": 0.0,
                    "timedOut": False,
                    "rc": -1,
                    "transcript": "",
                }
            rows.append(r)
            tag = "PASS" if r["passed"] else "FAIL"
            print(f"  [{tag}] {cid} s{s} ({r['elapsedS']}s, turns={r['numTurns']}, toolErr={r['numToolErrors']}) {' | '.join(r['failures'])[:120]}", flush=True)

    rows.sort(key=lambda r: (r["caseId"], r["sample"]))
    res_path = out_dir / "results.jsonl"
    with open(res_path, "w") as f:
        for r in rows:
            f.write(json.dumps(r) + "\n")

    write_summary(rows, out_dir, args.variant, args.model, args.baseline)


if __name__ == "__main__":
    main()
