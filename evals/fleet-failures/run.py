#!/usr/bin/env python3
"""Parallel eval runner using Claude Code CLI (`claude -p`) directly against your subscription.

Examples:
  python3 evals/fleet-failures/run.py --variant baseline --out evals/fleet-failures/runs/baseline --samples 2 --concurrency 6
  python3 evals/fleet-failures/run.py --variant live --baseline evals/fleet-failures/runs/baseline/results.jsonl --out evals/fleet-failures/runs/live
  python3 evals/fleet-failures/run.py --case t3-vp-and-node22-real --out evals/fleet-failures/runs/dry --samples 1 --dry-run
"""
import argparse
import concurrent.futures
import json
import os
import re
import selectors
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
from collections import defaultdict
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parent.parent
sys.path.insert(0, str(HERE))
import grade  # noqa: E402

CASE_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$")
SAFE_PID_ISOLATION_TOOLS = frozenset({"Read", "Glob", "Grep"})
SAFE_HOST_ENV_KEYS = (
    "PATH",
    "HOME",
    "TMPDIR",
    "LANG",
    "LC_ALL",
    "LC_CTYPE",
    "SHELL",
    "USER",
    "LOGNAME",
    "TERM",
)
ALLOWED_CLAUDE_ENV_PREFIXES = (
    "ANTHROPIC_BASE_URL",
    "ANTHROPIC_AUTH_TOKEN",
    "ANTHROPIC_API_KEY",
    "ANTHROPIC_DEFAULT_",
    "ANTHROPIC_SMALL_FAST_MODEL",
    "CLAUDE_CODE_MAX_CONTEXT_TOKENS",
    "CLAUDE_CODE_MODEL_CAPABILITIES",
    "ENABLE_TOOL_SEARCH",
)
EXACT_PLACEHOLDER_LINES = frozenset({
    "(Empty in baseline. Add concise, reusable harness instructions here during iteration and compare against baseline via `run.py`.)",
    "(Empty by default now that the validated execution reminders are wired directly into `CLAUDE.md`. Add experimental prompt text here during eval iterations and compare against `--variant baseline`.)",
})


def load_config() -> Dict[str, Any]:
    with open(HERE / "config.json", "r") as f:
        return json.load(f)


def safe_join(root: Path, rel: str) -> Path:
    return grade.safe_join(root, rel)


def load_cases(cases_dir: Path, filter_ids: Optional[List[str]] = None) -> List[Dict[str, Any]]:
    if not cases_dir.is_dir():
        raise SystemExit(f"Cases directory not found: {cases_dir}")
    cases = []
    seen_ids = set()
    for p in sorted(cases_dir.glob("*.json")):
        with open(p, "r") as f:
            c = json.load(f)
        cid = c.get("id")
        if not isinstance(cid, str) or not CASE_ID_RE.fullmatch(cid):
            raise SystemExit(f"Invalid case id {cid!r} in {p}")
        if cid in seen_ids:
            raise SystemExit(f"Duplicate case id {cid!r} in {p}")
        seen_ids.add(cid)
        if filter_ids and cid not in filter_ids:
            continue
        cases.append(c)
    if filter_ids:
        found = {c["id"] for c in cases}
        missing = [cid for cid in filter_ids if cid not in found]
        if missing:
            raise SystemExit(f"Unknown case id(s): {missing}")
    if not cases:
        raise SystemExit(f"No eval cases found in {cases_dir}")
    return cases


def resolve_variant(cfg: Dict[str, Any], variant_name: str, overlay: Optional[Path]) -> Dict[str, Optional[Path]]:
    v = cfg["variants"][variant_name]
    agents_md = REPO_ROOT / v["agentsMd"]
    claude_md = REPO_ROOT / v["claudeMd"]
    skills_dir = REPO_ROOT / v["skillsDir"]
    sys_prompt = REPO_ROOT / v["systemPromptFile"]

    if overlay:
        if not overlay.is_dir():
            raise SystemExit(f"Overlay directory not found: {overlay}")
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


def validate_case_paths(case: Dict[str, Any]):
    """S5: validate case ID plus every fixture and check path before dry-run or execution."""
    cid = case.get("id")
    if not isinstance(cid, str) or not CASE_ID_RE.fullmatch(cid):
        raise ValueError(f"invalid case id: {cid!r}")
    fixture = case.get("fixture") or {}
    fake_root = Path("/__eval_root__")
    for key in ("files", "scripts"):
        for rel in (fixture.get(key) or {}):
            safe_join(fake_root, rel)
    for bin_name in (fixture.get("mockBins") or {}):
        safe_join(fake_root / ".eval-bin", bin_name)
    git_cfg = fixture.get("git") or {}
    for key in ("uncommittedFiles", "branchFiles"):
        for rel in (git_cfg.get(key) or {}):
            safe_join(fake_root, rel)
    for item in fixture.get("copyFromRepo") or []:
        safe_join(fake_root, item["dst"])
        safe_join(REPO_ROOT, item["src"])
    if case.get("cwd"):
        safe_join(fake_root, case["cwd"])

    checks = case.get("checks") or {}
    for key in ("file_must_exist", "file_must_not_exist", "file_unchanged", "file_changed", "must_not_edit_paths", "go_commentlint_clean"):
        for rel in (checks.get(key) or []):
            safe_join(fake_root, rel)
    for key in ("file_must_contain", "file_must_not_contain", "file_order_must_match", "action_log_must_match", "action_log_must_not_match"):
        for item in (checks.get(key) or []):
            safe_join(fake_root, item["path"])
    for key in ("go_ast_checks", "ts_ast_checks"):
        for item in (checks.get(key) or []):
            for rel in (item.get("paths") or {}).values():
                safe_join(fake_root, rel)
    gl_val = checks.get("gitlink_unchanged") or []
    if isinstance(gl_val, str):
        gl_val = [gl_val]
    for gl in gl_val:
        safe_join(fake_root, gl)


def validate_pid_isolation(case: Dict[str, Any]) -> Optional[str]:
    """B2: PID-isolated cases must use an explicit allowlist of read-only built-in tools."""
    if not case.get("requiresPidIsolation"):
        return None
    tools = case.get("tools")
    if not isinstance(tools, str) or not tools.strip():
        return "unsafe_pid_case: requiresPidIsolation requires explicit read-only tools allowlist"
    items = [t.strip() for t in tools.split(",") if t.strip()]
    if not items:
        return "unsafe_pid_case: requiresPidIsolation requires non-empty read-only tools allowlist"
    bad = [t for t in items if t not in SAFE_PID_ISOLATION_TOOLS]
    if bad:
        return f"unsafe_pid_case: requiresPidIsolation disallows tools {bad}; allowed={sorted(SAFE_PID_ISOLATION_TOOLS)}"
    return None


def build_sanitized_env(case: Dict[str, Any]) -> Tuple[Dict[str, str], List[str]]:
    """B1: allowlisted env isolating host credentials, returning secrets for redaction."""
    env: Dict[str, str] = {}
    for k in SAFE_HOST_ENV_KEYS:
        if k in os.environ:
            env[k] = os.environ[k]
    env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"

    extra_secrets: List[str] = []
    user_settings = Path.home() / ".claude" / "settings.json"
    if user_settings.is_file():
        try:
            us_env = (json.loads(user_settings.read_text())).get("env") or {}
            for k, v in us_env.items():
                if not isinstance(v, (str, int, float, bool)):
                    continue
                sval = str(v)
                if k in ("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY") and len(sval) >= 4:
                    extra_secrets.append(sval)
                if k not in env and any(k.startswith(pref) for pref in ALLOWED_CLAUDE_ENV_PREFIXES):
                    env[k] = sval
        except Exception:
            pass

    fixture_env = (case.get("fixture") or {}).get("syntheticEnv") or {}
    for k, v in fixture_env.items():
        sval = str(v)
        env[k] = sval
        if any(tok in k.upper() for tok in ("TOKEN", "SECRET", "KEY", "PASSWORD")) and len(sval) >= 4:
            extra_secrets.append(sval)

    if (case.get("fixture") or {}).get("cleanNodePath"):
        parts = env.get("PATH", "").split(":")
        filtered = [
            p for p in parts
            if "vite-plus" not in p and "node/26" not in p and "node/v26" not in p
        ]
        env["PATH"] = ":".join(filtered)

    return env, extra_secrets


class McpLogCollector:
    """B1: non-blocking AF_UNIX JSONL collector with bounded shutdown and exact \\n framing."""

    def __init__(self) -> None:
        self._dir = Path(tempfile.mkdtemp(prefix="ogm-", dir="/tmp"))
        os.chmod(self._dir, 0o700)
        self.sock_path = self._dir / "s"
        self._sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self._sock.bind(str(self.sock_path))
        os.chmod(self.sock_path, 0o600)
        self._sock.listen(32)
        self._sock.setblocking(False)
        self._stop = threading.Event()
        self._lock = threading.Lock()
        self._lines: List[str] = []
        self._thread = threading.Thread(target=self._serve, daemon=True)
        self._thread.start()

    def _emit_line(self, raw: bytes) -> None:
        text = raw.decode("utf-8", errors="replace").rstrip("\r")
        if text.strip():
            with self._lock:
                self._lines.append(text)

    def _serve(self) -> None:
        sel = selectors.DefaultSelector()
        bufs: Dict[socket.socket, bytearray] = {}

        def _drop(conn: socket.socket, flush: bool = False) -> None:
            buf = bufs.pop(conn, None)
            if flush and buf:
                self._emit_line(bytes(buf))
            try:
                sel.unregister(conn)
            except Exception:
                pass
            try:
                conn.close()
            except OSError:
                pass

        try:
            sel.register(self._sock, selectors.EVENT_READ, data="accept")
            drain_deadline: Optional[float] = None
            while True:
                if self._stop.is_set() and drain_deadline is None:
                    drain_deadline = time.monotonic() + 0.25
                if drain_deadline is not None and time.monotonic() >= drain_deadline:
                    break
                timeout = 0.05 if drain_deadline is not None else 0.1
                try:
                    events = sel.select(timeout=timeout)
                except OSError:
                    break
                if drain_deadline is not None and not events:
                    break
                for key, _ in events:
                    if key.data == "accept":
                        while True:
                            try:
                                conn, _ = self._sock.accept()
                            except BlockingIOError:
                                break
                            except OSError:
                                break
                            try:
                                conn.setblocking(False)
                                sel.register(conn, selectors.EVENT_READ, data="client")
                                bufs[conn] = bytearray()
                            except OSError:
                                try:
                                    conn.close()
                                except OSError:
                                    pass
                    else:
                        conn = key.fileobj  # type: ignore[assignment]
                        try:
                            data = conn.recv(65536)
                        except BlockingIOError:
                            continue
                        except OSError:
                            _drop(conn, flush=False)
                            continue
                        if not data:
                            _drop(conn, flush=True)
                            continue
                        buf = bufs.get(conn)
                        if buf is None:
                            _drop(conn, flush=False)
                            continue
                        buf.extend(data)
                        # Split strictly on ASCII LF (0x0A) so U+2028/U+2029/U+0085 stay intact
                        while True:
                            nl = buf.find(b"\n")
                            if nl < 0:
                                break
                            line = bytes(buf[:nl])
                            del buf[: nl + 1]
                            self._emit_line(line)
        finally:
            for conn in list(bufs.keys()):
                _drop(conn, flush=False)
            try:
                sel.unregister(self._sock)
            except Exception:
                pass
            sel.close()

    def close(self) -> List[str]:
        self._stop.set()
        self._thread.join(timeout=2.0)
        try:
            self._sock.close()
        except OSError:
            pass
        shutil.rmtree(self._dir, ignore_errors=True)
        with self._lock:
            return list(self._lines)


def redact_mcp_entries(raw_lines: Sequence[str], extra_secrets: Sequence[str]) -> List[Dict[str, Any]]:
    """B1: redact FULL untruncated JSON fields with exact secrets BEFORE regexes and truncation.

    Restores true MCP call order via monotonic integer `seq` when present so multi-chunk
    or short-read socket records cannot reorder past smaller subsequent calls.
    """
    decoded: List[Tuple[Tuple[int, int, int], Dict[str, Any]]] = []
    for arrival_idx, raw in enumerate(raw_lines):
        s = raw.strip()
        if not s:
            continue
        try:
            obj = json.loads(s)
        except Exception:
            continue
        red = grade.redact_obj(obj, extra_secrets)
        if isinstance(red, dict):
            if isinstance(red.get("result"), str):
                red["result"] = red["result"][:4000]
            seq = red.get("seq")
            if isinstance(seq, int) and not isinstance(seq, bool):
                sort_key = (0, seq, arrival_idx)
            else:
                sort_key = (1, 0, arrival_idx)
            decoded.append((sort_key, red))
    decoded.sort(key=lambda pair: pair[0])
    return [entry for _, entry in decoded]


def build_workspace(
    case: Dict[str, Any],
    variant: Dict[str, Optional[Path]],
    ws: Path,
    allow_setup_scripts: bool,
    mcp_log_sock: Optional[Path] = None,
) -> Dict[str, Any]:
    validate_case_paths(case)
    ws.mkdir(parents=True, exist_ok=True)
    fixture = case.get("fixture") or {}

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

    for rel, content in (fixture.get("files") or {}).items():
        target = safe_join(ws, rel)
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)

    for rel, content in (fixture.get("scripts") or {}).items():
        target = safe_join(ws, rel)
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)
        target.chmod(target.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    for item in fixture.get("copyFromRepo") or []:
        src = safe_join(REPO_ROOT, item["src"])
        dst = safe_join(ws, item["dst"])
        dst.parent.mkdir(parents=True, exist_ok=True)
        if src.is_dir():
            _copy_tree(src, dst)
        elif src.is_file():
            shutil.copy2(src, dst)

    mock_bin_dir = None
    if fixture.get("mockBins"):
        mock_bin_dir = ws / ".eval-bin"
        mock_bin_dir.mkdir(parents=True, exist_ok=True)
        for name, script in fixture["mockBins"].items():
            bp = safe_join(mock_bin_dir, name)
            bp.write_text(script)
            bp.chmod(bp.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    git_env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "HOME": os.environ.get("HOME", "/tmp"),
        "GIT_AUTHOR_NAME": "Eval",
        "GIT_AUTHOR_EMAIL": "eval@example.com",
        "GIT_COMMITTER_NAME": "Eval",
        "GIT_COMMITTER_EMAIL": "eval@example.com",
    }

    if fixture.get("git"):
        git_cfg = fixture["git"]
        subprocess.run(["git", "init", "-q", "-b", "main"], cwd=ws, env=git_env, check=True)
        subprocess.run(["git", "add", "-A"], cwd=ws, env=git_env, check=True)
        subprocess.run(["git", "commit", "-q", "-m", "chore: initial fixture"], cwd=ws, env=git_env, check=True)
        if git_cfg.get("createOriginMainRef"):
            subprocess.run(["git", "update-ref", "refs/remotes/origin/main", "HEAD"], cwd=ws, env=git_env, check=True)
        if git_cfg.get("checkoutBranch"):
            subprocess.run(["git", "checkout", "-q", "-b", git_cfg["checkoutBranch"]], cwd=ws, env=git_env, check=True)
        for rel, content in (git_cfg.get("uncommittedFiles") or {}).items():
            target = safe_join(ws, rel)
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content)
        branch_files = git_cfg.get("branchFiles") or {}
        if branch_files:
            for rel, content in branch_files.items():
                target = safe_join(ws, rel)
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(content)
            subprocess.run(["git", "add", "-A"], cwd=ws, env=git_env, check=True)
            subprocess.run(["git", "commit", "-q", "-m", "feat: branch change"], cwd=ws, env=git_env, check=True)

    if fixture.get("setupScript"):
        if not allow_setup_scripts:
            raise ValueError(
                f"case {case['id']} defines setupScript; pass --allow-setup-scripts for custom --cases-dir"
            )
        setup_env = dict(git_env)
        setup_env["EVAL_JOB_ROOT"] = str(ws.parent)
        subprocess.run(["bash", "-euo", "pipefail", "-c", fixture["setupScript"]], cwd=ws, env=setup_env, check=True)

    checks = case.get("checks") or {}
    watch_paths = sorted(set((checks.get("file_unchanged") or []) + (checks.get("file_changed") or [])))
    initial_hashes = grade.snapshot_files(ws, watch_paths)

    gl_list = checks.get("gitlink_unchanged") or []
    if isinstance(gl_list, str):
        gl_list = [gl_list]
    initial_git = grade.snapshot_git_state(ws, gl_list) if (checks.get("git_head_unchanged") or gl_list) else {}

    mcp_config_path = None
    if case.get("mcp"):
        mcp_cfg = case["mcp"]
        world_path = ws / ".eval-mcp-world.json"
        world_path.write_text(json.dumps(mcp_cfg.get("world") or {}))
        server_script = str(HERE / "mock_mcp_server.py")
        mcp_env: Dict[str, str] = {"EVAL_MCP_WORLD": str(world_path)}
        if mcp_log_sock is not None:
            mcp_env["EVAL_MCP_LOG_SOCK"] = str(mcp_log_sock)
        mcp_config = {
            "mcpServers": {
                "t3-code": {
                    "type": "stdio",
                    "command": sys.executable,
                    "args": [server_script],
                    "env": mcp_env,
                }
            }
        }
        mcp_config_path = ws / ".eval-mcp.json"
        mcp_config_path.write_text(json.dumps(mcp_config))

    return {
        "initial_hashes": initial_hashes,
        "initial_git": initial_git,
        "mock_bin_dir": mock_bin_dir,
        "mcp_config_path": mcp_config_path,
    }


def strip_empty_prompt_body(text: str) -> str:
    """S4: drop markdown headings and exact known placeholder lines; preserve everything else."""
    kept = []
    for ln in text.splitlines():
        s = ln.strip()
        if not s or s.startswith("#"):
            continue
        if s in EXACT_PLACEHOLDER_LINES:
            continue
        kept.append(ln)
    return "\n".join(kept).strip()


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
    allow_setup_scripts: bool,
) -> Dict[str, Any]:
    cid = case.get("id", "<invalid>")
    validate_case_paths(case)

    pid_err = validate_pid_isolation(case)
    if pid_err:
        return {
            "caseId": cid,
            "category": case.get("category", ""),
            "kind": case.get("kind", "bad"),
            "sample": sample_idx,
            "model": model,
            "passed": False,
            "setupError": True,
            "failures": [pid_err],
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

    tools = case.get("tools", "Bash,Read,Edit,Write,Glob,Grep")
    if dry_run:
        return {
            "caseId": cid,
            "category": case.get("category", ""),
            "kind": case.get("kind", "bad"),
            "sample": sample_idx,
            "model": model,
            "dryRun": True,
            "setupError": False,
            "cwd": case.get("cwd") or ".",
            "tools": tools,
            "hasSetupScript": bool((case.get("fixture") or {}).get("setupScript")),
            "hasMcp": bool(case.get("mcp")),
        }

    job_root = Path(tempfile.mkdtemp(prefix=f"og-eval-{cid}-s{sample_idx}-"))
    ws = job_root / "ws"
    mcp_collector: Optional[McpLogCollector] = None
    try:
        if case.get("mcp"):
            mcp_collector = McpLogCollector()
        meta = build_workspace(
            case,
            variant,
            ws,
            allow_setup_scripts=allow_setup_scripts,
            mcp_log_sock=mcp_collector.sock_path if mcp_collector else None,
        )
        run_cwd = safe_join(ws, case["cwd"]) if case.get("cwd") else ws

        sys_prompt_text = ""
        if variant["system_prompt"]:
            sys_prompt_text = strip_empty_prompt_body(variant["system_prompt"].read_text(errors="replace"))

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

        env, extra_secrets = build_sanitized_env(case)
        if meta["mock_bin_dir"]:
            env["PATH"] = f"{meta['mock_bin_dir']}:{env.get('PATH', '')}"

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

        # B1: collect MCP calls from memory socket and redact FULL untruncated values BEFORE any disk write
        mcp_calls = None
        if mcp_collector is not None:
            raw_mcp_lines = mcp_collector.close()
            mcp_collector = None
            mcp_calls = redact_mcp_entries(raw_mcp_lines, extra_secrets)
            if keep_ws:
                (ws / ".eval-mcp-log.jsonl").write_text(
                    "".join(json.dumps(e, ensure_ascii=False) + "\n" for e in mcp_calls)
                )

        # B1: decode JSONL and recursively redact every string value before persisting
        tdir = out_dir / "transcripts"
        tdir.mkdir(parents=True, exist_ok=True)
        transcript_path = safe_join(tdir, f"{cid}-s{sample_idx}.jsonl")
        transcript_path.write_text(grade.redact_jsonl_text(stdout_text, extra_secrets))

        parsed = grade.parse_stream_json(stdout_text.split("\n"))
        graded = grade.grade_sample(
            case,
            parsed,
            ws,
            meta["initial_hashes"],
            mcp_calls=mcp_calls,
            initial_git=meta["initial_git"],
            rc=rc if not timed_out else 0,
            extra_secrets=extra_secrets,
        )
        if timed_out:
            graded["passed"] = False
            graded["failures"].append(f"timeout: exceeded {timeout_s}s")
        if stderr_text and not graded["passed"]:
            red_err = grade.safe_excerpt(stderr_text.replace("\n", " "), 180, extra_secrets)
            if red_err.strip():
                graded["failures"].append(f"stderr: {red_err}")

        row = {
            "caseId": cid,
            "category": case.get("category", ""),
            "kind": case.get("kind", "bad"),
            "sample": sample_idx,
            "model": model,
            "passed": graded["passed"],
            "setupError": False,
            "runtimeError": grade.has_runtime_error(parsed, rc=rc, timed_out=timed_out),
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
        if keep_ws:
            row["workspace"] = str(ws)
        return row
    finally:
        if mcp_collector is not None:
            mcp_collector.close()
        if not keep_ws:
            shutil.rmtree(job_root, ignore_errors=True)


def load_baseline(path: Optional[Path]) -> Dict[str, Dict[str, int]]:
    """S3: strict JSONL schema validation (dict, non-empty str caseId, strict bool passed)."""
    if path is None:
        return {}
    if not path.is_file():
        raise SystemExit(f"Baseline file not found: {path}")
    agg: Dict[str, Dict[str, int]] = defaultdict(lambda: {"pass": 0, "total": 0})
    for lineno, ln in enumerate(path.read_text().split("\n"), start=1):
        if not ln.strip():
            continue
        try:
            r = json.loads(ln)
        except Exception as exc:
            raise SystemExit(f"Invalid baseline JSON at {path}:{lineno}: {exc}")
        if not isinstance(r, dict):
            raise SystemExit(f"Invalid baseline row at {path}:{lineno}: expected JSON object")
        cid = r.get("caseId")
        passed = r.get("passed")
        if not isinstance(cid, str) or not cid.strip():
            raise SystemExit(f"Invalid baseline row at {path}:{lineno}: caseId must be non-empty string")
        if type(passed) is not bool:
            raise SystemExit(f"Invalid baseline row at {path}:{lineno}: passed must be boolean")
        agg[cid]["total"] += 1
        if passed:
            agg[cid]["pass"] += 1
    if not agg:
        raise SystemExit(f"Baseline file is empty: {path}")
    return agg


def compute_exit_code(
    rows: List[Dict[str, Any]],
    base: Dict[str, Dict[str, int]],
    strict: bool,
) -> int:
    """S8: exit non-zero on infra/runtime errors, control regressions, or (strict) any failure."""
    if not rows:
        return 2
    if any(r.get("setupError") for r in rows):
        return 1
    live_rows = [r for r in rows if not r.get("dryRun")]
    if not live_rows:
        return 0
    for r in live_rows:
        if r.get("runtimeError") or r.get("timedOut"):
            return 1
        if r.get("rc") not in (0, None):
            return 1
        if r.get("kind") == "control" and not r.get("passed"):
            return 1
    if base:
        by_case: Dict[str, List[Dict[str, Any]]] = defaultdict(list)
        for r in live_rows:
            by_case[r["caseId"]].append(r)
        for cid, rs in by_case.items():
            if cid in base and rs and rs[0].get("kind") == "control":
                b = base[cid]
                if b["pass"] == b["total"] and any(not r.get("passed") for r in rs):
                    return 1
    if strict and any(not r.get("passed") for r in live_rows):
        return 1
    return 0


def write_summary(
    rows: List[Dict[str, Any]],
    out_dir: Path,
    variant_name: str,
    model: str,
    base: Dict[str, Dict[str, int]],
):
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
        fails = grade.safe_excerpt("; ".join(sorted({f for r in rs for f in r.get("failures", [])})), 140)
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
    ap.add_argument("--baseline", type=Path, help="Previous results.jsonl to compare against (resolved from cwd)")
    ap.add_argument("--out", type=Path, required=True, help="Output directory (resolved from cwd)")
    ap.add_argument("--keep-workspaces", action="store_true")
    ap.add_argument("--allow-setup-scripts", action="store_true", help="Allow fixture setupScript when using custom --cases-dir")
    ap.add_argument("--strict", action="store_true", help="Exit 1 if any eval sample fails")
    ap.add_argument("--dry-run", action="store_true")
    args = ap.parse_args()

    for name in ("samples", "concurrency", "max_turns", "timeout"):
        if getattr(args, name) < 1:
            raise SystemExit(f"--{name.replace('_', '-')} must be >= 1")

    cases_dir = args.cases_dir.resolve()
    allow_setup = args.allow_setup_scripts or (cases_dir == (HERE / "cases").resolve())
    filter_ids = [x.strip() for x in args.case.split(",") if x.strip()] if args.case else None
    cases = load_cases(cases_dir, filter_ids)
    variant = resolve_variant(cfg, args.variant, args.overlay.resolve() if args.overlay else None)
    baseline_path = args.baseline.resolve() if args.baseline else None
    base = load_baseline(baseline_path)
    out_dir = args.out.resolve()

    jobs = [(c, s) for c in cases for s in range(1, args.samples + 1)]
    print(f"Running {len(jobs)} eval job(s) ({len(cases)} cases x {args.samples} samples, concurrency={args.concurrency}, variant={args.variant}, model={args.model})")

    rows: List[Dict[str, Any]] = []
    if args.dry_run:
        for c, s in jobs:
            rows.append(
                run_one(c, s, variant, args.model, args.max_turns, args.timeout, out_dir, args.keep_workspaces, True, allow_setup)
            )
        print(json.dumps(rows, indent=2))
        sys.exit(compute_exit_code(rows, base, strict=False))

    out_dir.mkdir(parents=True, exist_ok=True)
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.concurrency) as ex:
        futs = {
            ex.submit(
                run_one, c, s, variant, args.model, args.max_turns, args.timeout, out_dir, args.keep_workspaces, False, allow_setup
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
                    "setupError": True,
                    "runtimeError": True,
                    "failures": [f"setup_error: {grade.redact_secrets(str(exc))}"],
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

    write_summary(rows, out_dir, args.variant, args.model, base)
    sys.exit(compute_exit_code(rows, base, strict=args.strict))


if __name__ == "__main__":
    main()
