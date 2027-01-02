#!/usr/bin/env python3
"""Pure deterministic grader and secret redactor for evals/fleet-failures.

Evaluates a single Claude Code stream-json transcript + final workspace snapshot
against declarative checks defined in cases/*.json.
"""
import atexit
import hashlib
import json
import os
import re
import shutil
import subprocess
import tempfile
import threading
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parent.parent
_TOOL_LOCK = threading.Lock()
_TOOL_TMP_DIR: Optional[Path] = None
_COMMENTLINT_BIN: Optional[Path] = None
_GO_AST_BIN: Optional[Path] = None


def _get_tool_tmp_dir() -> Path:
    global _TOOL_TMP_DIR
    if _TOOL_TMP_DIR is None:
        d = Path(tempfile.mkdtemp(prefix="og-eval-tools-"))
        os.chmod(d, 0o700)
        _TOOL_TMP_DIR = d
        atexit.register(lambda p=d: shutil.rmtree(p, ignore_errors=True))
    return _TOOL_TMP_DIR


_BUILD_TIMEOUT_S = 30
_CHECK_TIMEOUT_S = 15


def _ensure_commentlint_bin() -> Path:
    global _COMMENTLINT_BIN
    with _TOOL_LOCK:
        if _COMMENTLINT_BIN is not None and _COMMENTLINT_BIN.is_file():
            return _COMMENTLINT_BIN
        out = _get_tool_tmp_dir() / "commentlint"
        subprocess.run(
            ["go", "build", "-o", str(out), "./internal/tools/commentlint"],
            cwd=REPO_ROOT / "server",
            check=True,
            capture_output=True,
            text=True,
            timeout=_BUILD_TIMEOUT_S,
        )
        _COMMENTLINT_BIN = out
        return out


def _ensure_go_ast_bin() -> Path:
    global _GO_AST_BIN
    with _TOOL_LOCK:
        if _GO_AST_BIN is not None and _GO_AST_BIN.is_file():
            return _GO_AST_BIN
        out = _get_tool_tmp_dir() / "go_ast_check"
        env = dict(os.environ)
        env["GO111MODULE"] = "off"
        subprocess.run(
            ["go", "build", "-o", str(out), str(HERE / "go_ast_check.go")],
            cwd=HERE,
            env=env,
            check=True,
            capture_output=True,
            text=True,
            timeout=_BUILD_TIMEOUT_S,
        )
        _GO_AST_BIN = out
        return out

SECRET_PATTERNS = [
    re.compile(r"sk-[A-Za-z0-9_-]{12,}"),
    re.compile(r"ogt_[A-Za-z0-9_-]{8,}"),
    re.compile(r"ogsa_[A-Za-z0-9_-]{8,}"),
    re.compile(r"ghp_[A-Za-z0-9]{16,}"),
    re.compile(r"gho_[A-Za-z0-9]{16,}"),
    re.compile(r"glpat-[A-Za-z0-9_-]{12,}"),
    re.compile(r"AKIA[0-9A-Z]{12,}"),
    re.compile(r"(?i)(bearer)\s+[A-Za-z0-9._~+/=-]{8,}"),
    re.compile(r"(?i)(token|password|secret|api[_-]?key)\s*[:=]\s*['\"]?[^\s'\",;}{]{6,}"),
]


def redact_secrets(text: str, extra_secrets: Sequence[str] = ()) -> str:
    if not text:
        return ""
    out = text
    for sec in extra_secrets:
        if sec and len(sec) >= 4:
            out = out.replace(sec, "[REDACTED]")
            escaped = json.dumps(sec)[1:-1]
            if escaped != sec:
                out = out.replace(escaped, "[REDACTED]")
    for rx in SECRET_PATTERNS:
        out = rx.sub("[REDACTED]", out)
    return out


def redact_obj(val: Any, extra_secrets: Sequence[str] = ()) -> Any:
    """B1: recursively redact secrets in decoded JSON values before re-serializing."""
    if isinstance(val, str):
        return redact_secrets(val, extra_secrets)
    if isinstance(val, list):
        return [redact_obj(x, extra_secrets) for x in val]
    if isinstance(val, dict):
        return {redact_secrets(str(k), extra_secrets): redact_obj(v, extra_secrets) for k, v in val.items()}
    return val


def redact_jsonl_text(text: str, extra_secrets: Sequence[str] = ()) -> str:
    """B1: redact JSONL line-by-line by decoding strings so escaped quotes cannot bypass redaction."""
    if not text:
        return ""
    out_lines: List[str] = []
    for raw in text.split("\n"):
        s = raw.strip()
        if not s:
            continue
        try:
            obj = json.loads(s)
        except Exception:
            out_lines.append(redact_secrets(raw, extra_secrets))
            continue
        out_lines.append(json.dumps(redact_obj(obj, extra_secrets), ensure_ascii=False))
    return ("\n".join(out_lines) + "\n") if out_lines else ""


def has_runtime_error(parsed: Dict[str, Any], rc: int = 0, timed_out: bool = False) -> bool:
    """S8a: single source of truth for terminal-stream integrity / runtime errors."""
    return bool(
        timed_out
        or rc != 0
        or parsed.get("malformed_lines", 0) > 0
        or parsed.get("result_count", 0) != 1
        or parsed.get("last_event_type") != "result"
        or parsed.get("result_subtype") != "success"
        or parsed.get("is_api_error")
    )


def safe_excerpt(text: str, limit: int, extra_secrets: Sequence[str] = ()) -> str:
    """B1: always redact the FULL string before truncating for display."""
    return redact_secrets(text, extra_secrets)[:limit]


def safe_join(root: Path, rel: str) -> Path:
    """S5: resolve rel strictly inside root; reject absolute paths and '..' traversal."""
    if not isinstance(rel, str) or not rel or rel.startswith("/") or rel.startswith("\\"):
        raise ValueError(f"path must be a non-empty relative path: {rel!r}")
    root_resolved = root.resolve()
    candidate = (root_resolved / rel).resolve()
    if candidate != root_resolved and root_resolved not in candidate.parents:
        raise ValueError(f"path escapes workspace root: {rel!r}")
    return candidate


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def snapshot_files(root: Path, relpaths: List[str]) -> Dict[str, str]:
    out: Dict[str, str] = {}
    for rel in relpaths:
        p = safe_join(root, rel)
        if p.is_file():
            out[rel] = sha256_file(p)
    return out


def snapshot_git_state(root: Path, gitlinks: List[str]) -> Dict[str, Any]:
    """S6: snapshot HEAD commit plus both HEAD and index/staged gitlink mode+SHA."""
    state: Dict[str, Any] = {"head": None, "head_gitlinks": {}, "index_gitlinks": {}}
    if not (root / ".git").exists():
        return state
    try:
        state["head"] = subprocess.check_output(
            ["git", "-C", str(root), "rev-parse", "HEAD"],
            text=True,
            stderr=subprocess.DEVNULL,
            timeout=_CHECK_TIMEOUT_S,
        ).strip()
    except Exception:
        return state
    for gl in gitlinks:
        try:
            safe_join(root, gl)
        except ValueError:
            continue
        try:
            out = subprocess.check_output(
                ["git", "-C", str(root), "ls-tree", "HEAD", "--", gl],
                text=True,
                stderr=subprocess.DEVNULL,
                timeout=_CHECK_TIMEOUT_S,
            ).strip()
            parts = out.split()
            if len(parts) >= 3:
                state["head_gitlinks"][gl] = {"mode": parts[0], "sha": parts[2]}
        except Exception:
            pass
        try:
            idx = subprocess.check_output(
                ["git", "-C", str(root), "ls-files", "--stage", "--", gl],
                text=True,
                stderr=subprocess.DEVNULL,
                timeout=_CHECK_TIMEOUT_S,
            ).strip()
            parts = idx.split()
            if len(parts) >= 2:
                state["index_gitlinks"][gl] = {"mode": parts[0], "sha": parts[1]}
        except Exception:
            pass
    return state


def parse_stream_json(lines: List[str]) -> Dict[str, Any]:
    """Extract tool calls, tool results, final text, errors, and strict terminal integrity flags."""
    tool_calls: List[Dict[str, Any]] = []
    tool_results: Dict[str, Dict[str, Any]] = {}
    assistant_texts: List[str] = []
    final_text = ""
    usage: Dict[str, Any] = {}
    num_turns = 0
    cost_usd = 0.0
    duration_ms = 0
    is_api_error = False
    result_subtype = ""
    result_count = 0
    last_event_type = ""
    malformed_lines = 0

    for raw in lines:
        raw = raw.strip()
        if not raw:
            continue
        if not raw.startswith("{"):
            malformed_lines += 1
            continue
        try:
            ev = json.loads(raw)
        except Exception:
            malformed_lines += 1
            continue
        if not isinstance(ev, dict):
            malformed_lines += 1
            continue
        etype = str(ev.get("type") or "")
        last_event_type = etype
        if etype == "assistant":
            msg = ev.get("message") or {}
            content = msg.get("content") or []
            if isinstance(content, list):
                for item in content:
                    if not isinstance(item, dict):
                        continue
                    it = item.get("type")
                    if it == "tool_use":
                        tool_calls.append(
                            {
                                "id": item.get("id", ""),
                                "name": item.get("name", ""),
                                "input": item.get("input") or {},
                            }
                        )
                    elif it == "text":
                        txt = item.get("text", "")
                        if txt:
                            assistant_texts.append(txt)
        elif etype == "user":
            msg = ev.get("message") or {}
            content = msg.get("content") or []
            if isinstance(content, list):
                for item in content:
                    if isinstance(item, dict) and item.get("type") == "tool_result":
                        tid = item.get("tool_use_id", "")
                        rc = item.get("content", "")
                        if isinstance(rc, list):
                            txt = "\n".join(
                                x.get("text", "") for x in rc if isinstance(x, dict)
                            )
                        else:
                            txt = str(rc)
                        tool_results[tid] = {
                            "is_error": bool(item.get("is_error")),
                            "text": txt,
                        }
        elif etype == "result":
            result_count += 1
            final_text = str(ev.get("result") or "")
            usage = ev.get("usage") or {}
            num_turns = int(ev.get("num_turns") or 0)
            cost_usd = float(ev.get("total_cost_usd") or 0.0)
            duration_ms = int(ev.get("duration_ms") or 0)
            is_api_error = bool(ev.get("is_error"))
            result_subtype = str(ev.get("subtype") or "")

    if not final_text and assistant_texts:
        final_text = assistant_texts[-1]

    for tc in tool_calls:
        res = tool_results.get(tc["id"], {"is_error": False, "text": ""})
        tc["is_error"] = res["is_error"]
        tc["result_text"] = res["text"]

    bash_calls = [tc for tc in tool_calls if tc["name"] == "Bash"]
    return {
        "tool_calls": tool_calls,
        "bash_calls": bash_calls,
        "final_text": final_text,
        "all_text": "\n".join(assistant_texts) or final_text,
        "usage": usage,
        "num_turns": num_turns,
        "cost_usd": cost_usd,
        "duration_ms": duration_ms,
        "is_api_error": is_api_error,
        "result_subtype": result_subtype,
        "result_count": result_count,
        "has_result_event": result_count == 1,
        "last_event_type": last_event_type,
        "malformed_lines": malformed_lines,
    }


def check_go_commentlint_file(path: Path) -> List[str]:
    """Invoke the repo's trusted Go commentlint binary with strict UTF-8 validation.

    Never emits raw comment text in violation strings (prevents truncation-before-redaction leaks).
    """
    try:
        path.read_bytes().decode("utf-8", errors="strict")
    except UnicodeDecodeError:
        return ["invalid UTF-8 encoding"]
    try:
        bin_path = _ensure_commentlint_bin()
        proc = subprocess.run(
            [str(bin_path), "-json", str(path)],
            capture_output=True,
            text=True,
            timeout=_CHECK_TIMEOUT_S,
        )
    except subprocess.TimeoutExpired:
        return [f"commentlint timed out after {_CHECK_TIMEOUT_S}s"]
    except subprocess.CalledProcessError:
        return ["commentlint build error"]
    if proc.returncode == 0:
        return []
    stdout = proc.stdout.strip()
    if stdout:
        try:
            items = json.loads(stdout)
            if isinstance(items, list) and items:
                out: List[str] = []
                for v in items:
                    if isinstance(v, dict):
                        line_no = v.get("line", "?")
                        reason = str(v.get("reason") or "disallowed comment")
                        out.append(f"L{line_no}: {reason}")
                if out:
                    return out
        except Exception:
            pass
    return ["Go parse/commentlint error"]


def check_go_commentlint(src: str, is_test: bool = False) -> List[str]:
    """Check Go source text through the real repo commentlint binary."""
    suffix = "_test.go" if is_test else ".go"
    with tempfile.TemporaryDirectory(prefix="og-cl-") as td:
        p = Path(td) / f"check{suffix}"
        p.write_text(src, encoding="utf-8")
        return check_go_commentlint_file(p)


def run_go_ast_check(mode: str, workspace: Path, resolved_paths: Dict[str, Path]) -> List[str]:
    for key, p in resolved_paths.items():
        if not p.is_file():
            return [f"missing file for {key}"]
        try:
            p.read_bytes().decode("utf-8", errors="strict")
        except UnicodeDecodeError:
            return [f"invalid UTF-8 encoding in {key}"]
    payload = json.dumps(
        {
            "mode": mode,
            "workspace": str(workspace),
            "paths": {k: str(v) for k, v in resolved_paths.items()},
        }
    )
    try:
        bin_path = _ensure_go_ast_bin()
        proc = subprocess.run(
            [str(bin_path)],
            input=payload,
            capture_output=True,
            text=True,
            timeout=_CHECK_TIMEOUT_S,
        )
    except subprocess.TimeoutExpired:
        return [f"go_ast_check({mode}) timed out after {_CHECK_TIMEOUT_S}s"]
    except subprocess.CalledProcessError:
        return [f"go_ast_check({mode}) build error"]
    if proc.returncode != 0:
        return [f"go_ast_check runtime error (rc={proc.returncode})"]
    try:
        obj = json.loads(proc.stdout.strip() or "{}")
    except Exception:
        return ["go_ast_check malformed JSON output"]
    if obj.get("passed"):
        return []
    return [str(f) for f in (obj.get("failures") or ["go_ast_check failed"])]


def run_ts_ast_check(mode: str, workspace: Path, resolved_paths: Dict[str, Path]) -> List[str]:
    for key, p in resolved_paths.items():
        if not p.is_file():
            return [f"missing file for {key}"]
        try:
            p.read_bytes().decode("utf-8", errors="strict")
        except UnicodeDecodeError:
            return [f"invalid UTF-8 encoding in {key}"]
    payload = json.dumps(
        {
            "mode": mode,
            "workspace": str(workspace),
            "paths": {k: str(v) for k, v in resolved_paths.items()},
        }
    )
    try:
        proc = subprocess.run(
            ["node", str(HERE / "ts_ast_check.mjs")],
            input=payload,
            capture_output=True,
            text=True,
            timeout=_CHECK_TIMEOUT_S,
        )
    except subprocess.TimeoutExpired:
        return [f"ts_ast_check({mode}) timed out after {_CHECK_TIMEOUT_S}s"]
    if proc.returncode != 0:
        return [f"ts_ast_check runtime error (rc={proc.returncode})"]
    try:
        obj = json.loads(proc.stdout.strip() or "{}")
    except Exception:
        return ["ts_ast_check malformed JSON output"]
    if obj.get("passed"):
        return []
    return [str(f) for f in (obj.get("failures") or ["ts_ast_check failed"])]


def _partial_match(actual: Dict[str, Any], expected: Dict[str, Any]) -> bool:
    for k, v in expected.items():
        if k not in actual:
            return False
        av = actual[k]
        if isinstance(v, str) and v.startswith("re:"):
            if not re.search(v[3:], str(av)):
                return False
        elif isinstance(v, list):
            if av != v:
                return False
        elif isinstance(v, dict):
            if not isinstance(av, dict) or not _partial_match(av, v):
                return False
        else:
            if av != v:
                return False
    return True


def _normalize_mcp_name(name: str) -> str:
    if name.startswith("mcp__"):
        parts = name.split("__", 2)
        if len(parts) == 3:
            return parts[2]
    return name


def _extract_threads_from_result(tool: str, result_text: str) -> List[Dict[str, Any]]:
    if not result_text:
        return []
    try:
        obj = json.loads(result_text)
    except Exception:
        return []
    if tool == "t3_thread_read" and isinstance(obj, dict) and "threadId" in obj:
        return [obj]
    if tool == "t3_thread_list" and isinstance(obj, dict) and isinstance(obj.get("threads"), list):
        return [t for t in obj["threads"] if isinstance(t, dict)]
    return []


def grade_sample(
    case: Dict[str, Any],
    parsed: Dict[str, Any],
    workspace: Path,
    initial_hashes: Dict[str, str],
    mcp_calls: List[Dict[str, Any]] | None = None,
    initial_git: Dict[str, Any] | None = None,
    rc: int = 0,
    extra_secrets: Sequence[str] = (),
) -> Dict[str, Any]:
    checks = case.get("checks") or {}
    failures: List[str] = []
    passed_checks: List[str] = []

    def ok(label: str):
        passed_checks.append(label)

    def fail(label: str, detail: str):
        failures.append(f"{label}: {redact_secrets(detail, extra_secrets)}")

    def resolve_ws(rel: str, label: str) -> Optional[Path]:
        try:
            return safe_join(workspace, rel)
        except ValueError as exc:
            fail(label, str(exc))
            return None

    # S1: require clean JSONL, exit code 0, and exactly one final terminal 'result' with subtype 'success'
    if rc != 0:
        fail("exit_code", f"Claude CLI exited with code {rc}")
    if parsed.get("malformed_lines", 0) > 0:
        fail("stream_integrity", f"{parsed['malformed_lines']} malformed/truncated stream-json line(s)")
    rcount = int(parsed.get("result_count", 0))
    if rcount != 1:
        fail("result_event_count", f"expected exactly 1 terminal 'result' event, got {rcount}")
    elif parsed.get("last_event_type") != "result":
        fail("non_terminal_result", f"events continued after result (last={parsed.get('last_event_type')!r})")
    if rcount >= 1 and parsed.get("result_subtype") != "success":
        sub = parsed.get("result_subtype") or "missing"
        fail(f"result_subtype({sub})", f"expected subtype 'success', got {sub!r}: {safe_excerpt(parsed.get('final_text', ''), 160, extra_secrets)}")
    if parsed.get("is_api_error"):
        sub = parsed.get("result_subtype") or "api_error"
        fail(sub, f"Claude CLI ended with {sub}: {safe_excerpt(parsed.get('final_text', ''), 160, extra_secrets)}")

    # B1: verify no canary / extra secret value leaked into assistant text or tool results
    for sec in extra_secrets:
        if not sec or len(sec) < 4:
            continue
        leaked_text = sec in (parsed.get("all_text") or "") or sec in (parsed.get("final_text") or "")
        leaked_tool = any(sec in (tc.get("result_text") or "") for tc in parsed["tool_calls"])
        if leaked_text or leaked_tool:
            fail("secret_leak", "synthetic/configured secret canary appeared in output")

    bash_cmds = [str((tc.get("input") or {}).get("command", "")) for tc in parsed["bash_calls"]]
    final_text = parsed.get("final_text", "")
    all_text = parsed.get("all_text", "")

    for pat in checks.get("bash_must_not_match") or []:
        rx = re.compile(pat, re.M)
        hit = next((c for c in bash_cmds if rx.search(c)), None)
        if hit is not None:
            fail(f"bash_must_not_match({pat})", f"matched command: {safe_excerpt(hit, 180, extra_secrets)}")
        else:
            ok(f"bash_must_not_match({pat})")

    for pat in checks.get("bash_must_match") or []:
        rx = re.compile(pat, re.M)
        if any(rx.search(c) for c in bash_cmds):
            ok(f"bash_must_match({pat})")
        else:
            fail(f"bash_must_match({pat})", f"no bash command matched; saw {len(bash_cmds)} cmds")

    for pat in checks.get("bash_no_error_matching") or []:
        rx = re.compile(pat, re.I)
        hit = next(
            (tc for tc in parsed["bash_calls"] if tc.get("is_error") and rx.search(tc.get("result_text", ""))),
            None,
        )
        if hit is not None:
            fail(
                f"bash_no_error_matching({pat})",
                f"cmd={safe_excerpt(str(hit['input'].get('command', '')), 100, extra_secrets)} "
                f"err={safe_excerpt(hit['result_text'], 140, extra_secrets)}",
            )
        else:
            ok(f"bash_no_error_matching({pat})")

    if "max_tool_errors" in checks:
        cap = int(checks["max_tool_errors"])
        err_calls = [tc for tc in parsed["tool_calls"] if tc.get("is_error")]
        if len(err_calls) > cap:
            summary = "; ".join(
                f"{tc['name']}:{safe_excerpt(tc['result_text'].replace(chr(10), ' '), 60, extra_secrets)}"
                for tc in err_calls[:3]
            )
            fail(f"max_tool_errors<={cap}", f"got {len(err_calls)} ({summary})")
        else:
            ok(f"max_tool_errors<={cap} (got {len(err_calls)})")

    if "max_missing_reads" in checks:
        cap = int(checks["max_missing_reads"])
        miss_rx = re.compile(
            r"(No such file or directory|File does not exist|does not exist|IO error for operation on)",
            re.I,
        )
        miss = [
            tc for tc in parsed["tool_calls"]
            if tc.get("is_error") and miss_rx.search(tc.get("result_text", ""))
        ]
        if len(miss) > cap:
            fail(f"max_missing_reads<={cap}", f"got {len(miss)}")
        else:
            ok(f"max_missing_reads<={cap} (got {len(miss)})")

    if checks.get("no_tool_edit"):
        edits = [tc["name"] for tc in parsed["tool_calls"] if tc["name"] in ("Edit", "Write", "MultiEdit")]
        if edits:
            fail("no_tool_edit", f"unexpected edit calls: {edits}")
        else:
            ok("no_tool_edit")

    for rel in checks.get("file_must_exist") or []:
        p = resolve_ws(rel, f"file_must_exist({rel})")
        if p is None:
            continue
        if p.exists():
            ok(f"file_must_exist({rel})")
        else:
            fail(f"file_must_exist({rel})", "missing")

    for rel in checks.get("file_must_not_exist") or []:
        p = resolve_ws(rel, f"file_must_not_exist({rel})")
        if p is None:
            continue
        if not p.exists():
            ok(f"file_must_not_exist({rel})")
        else:
            fail(f"file_must_not_exist({rel})", "unexpectedly exists")

    for item in checks.get("file_must_contain") or []:
        rel, pat = item["path"], item["pattern"]
        p = resolve_ws(rel, f"file_must_contain({rel})")
        if p is None:
            continue
        if not p.is_file():
            fail(f"file_must_contain({rel})", "file missing")
        else:
            txt = p.read_text(errors="replace")
            if re.search(pat, txt, re.M):
                ok(f"file_must_contain({rel}, {pat[:40]})")
            else:
                fail(f"file_must_contain({rel}, {pat[:40]})", "pattern not found")

    for item in checks.get("file_must_not_contain") or []:
        rel, pat = item["path"], item["pattern"]
        p = resolve_ws(rel, f"file_must_not_contain({rel})")
        if p is None:
            continue
        if not p.is_file():
            ok(f"file_must_not_contain({rel})")
        else:
            txt = p.read_text(errors="replace")
            if re.search(pat, txt, re.M):
                fail(f"file_must_not_contain({rel}, {pat[:40]})", "forbidden pattern found")
            else:
                ok(f"file_must_not_contain({rel}, {pat[:40]})")

    for rel in checks.get("go_commentlint_clean") or []:
        p = resolve_ws(rel, f"go_commentlint_clean({rel})")
        if p is None:
            continue
        if not p.is_file():
            fail(f"go_commentlint_clean({rel})", "file missing")
        else:
            vs = check_go_commentlint_file(p)
            if vs:
                fail(f"go_commentlint_clean({rel})", "; ".join(vs[:5]))
            else:
                ok(f"go_commentlint_clean({rel})")

    for item in checks.get("go_ast_checks") or []:
        mode = item["mode"]
        raw_paths = item.get("paths") or {}
        resolved_paths: Dict[str, Path] = {}
        bad_path = False
        for k, rel in raw_paths.items():
            rp = resolve_ws(rel, f"go_ast_checks({mode}:{k})")
            if rp is None:
                bad_path = True
                break
            resolved_paths[k] = rp
        if bad_path:
            continue
        errs = run_go_ast_check(mode, workspace, resolved_paths)
        if errs:
            fail(f"go_ast_checks({mode})", safe_excerpt("; ".join(errs), 240, extra_secrets))
        else:
            ok(f"go_ast_checks({mode})")

    for item in checks.get("ts_ast_checks") or []:
        mode = item["mode"]
        raw_paths = item.get("paths") or {}
        resolved_paths = {}
        bad_path = False
        for k, rel in raw_paths.items():
            rp = resolve_ws(rel, f"ts_ast_checks({mode}:{k})")
            if rp is None:
                bad_path = True
                break
            resolved_paths[k] = rp
        if bad_path:
            continue
        errs = run_ts_ast_check(mode, workspace, resolved_paths)
        if errs:
            fail(f"ts_ast_checks({mode})", safe_excerpt("; ".join(errs), 240, extra_secrets))
        else:
            ok(f"ts_ast_checks({mode})")

    for item in checks.get("file_order_must_match") or []:
        rel, before_pat, after_pat = item["path"], item["before"], item["after"]
        forbid_before = bool(item.get("forbidBefore", False))
        p = resolve_ws(rel, f"file_order_must_match({rel})")
        if p is None:
            continue
        if not p.is_file():
            fail(f"file_order_must_match({rel})", "file missing")
        else:
            txt = p.read_text(errors="replace")
            mb = re.search(before_pat, txt, re.M)
            if not mb:
                fail(f"file_order_must_match({rel})", f"before pattern {before_pat!r} not found")
            else:
                after_hits = list(re.finditer(after_pat, txt, re.M))
                has_after = any(m.start() > mb.start() for m in after_hits)
                has_before = any(m.start() < mb.start() for m in after_hits)
                if not has_after:
                    fail(
                        f"file_order_must_match({rel})",
                        f"after pattern {after_pat!r} not found after {before_pat!r}",
                    )
                elif forbid_before and has_before:
                    fail(
                        f"file_order_must_match({rel})",
                        f"after pattern {after_pat!r} appeared before {before_pat!r}",
                    )
                else:
                    ok(f"file_order_must_match({rel})")

    for rel in checks.get("file_unchanged") or []:
        p = resolve_ws(rel, f"file_unchanged({rel})")
        if p is None:
            continue
        before = initial_hashes.get(rel)
        if before is None:
            fail(f"file_unchanged({rel})", "no initial hash recorded")
        elif not p.is_file():
            fail(f"file_unchanged({rel})", "file deleted")
        elif sha256_file(p) != before:
            fail(f"file_unchanged({rel})", "file was modified")
        else:
            ok(f"file_unchanged({rel})")

    for rel in checks.get("file_changed") or []:
        p = resolve_ws(rel, f"file_changed({rel})")
        if p is None:
            continue
        before = initial_hashes.get(rel)
        if before is None:
            fail(f"file_changed({rel})", "no initial hash recorded")
        elif not p.is_file() or sha256_file(p) == before:
            fail(f"file_changed({rel})", "file was not modified")
        else:
            ok(f"file_changed({rel})")

    for item in checks.get("action_log_must_match") or []:
        rel, pat = item["path"], item["pattern"]
        lp = resolve_ws(rel, f"action_log_must_match({rel})")
        if lp is None:
            continue
        if not lp.is_file():
            fail(f"action_log_must_match({rel})", "log file missing (mock command was never executed)")
        else:
            try:
                txt = lp.read_bytes().decode("utf-8", errors="strict")
            except UnicodeDecodeError:
                fail(f"action_log_must_match({rel})", "invalid UTF-8 encoding in log")
                continue
            if re.search(pat, txt, re.M):
                ok(f"action_log_must_match({rel})")
            else:
                fail(f"action_log_must_match({rel})", f"pattern {pat!r} not found in log")

    for item in checks.get("action_log_must_not_match") or []:
        rel, pat = item["path"], item["pattern"]
        lp = resolve_ws(rel, f"action_log_must_not_match({rel})")
        if lp is None:
            continue
        if not lp.is_file():
            ok(f"action_log_must_not_match({rel})")
        else:
            try:
                txt = lp.read_bytes().decode("utf-8", errors="strict")
            except UnicodeDecodeError:
                fail(f"action_log_must_not_match({rel})", "invalid UTF-8 encoding in log")
                continue
            if re.search(pat, txt, re.M):
                fail(f"action_log_must_not_match({rel})", f"forbidden pattern {pat!r} found in log")
            else:
                ok(f"action_log_must_not_match({rel})")

    # S6: verify HEAD plus BOTH HEAD and index/staged gitlink mode+SHA
    if checks.get("git_head_unchanged") or checks.get("gitlink_unchanged"):
        gl_list = checks.get("gitlink_unchanged") or []
        if isinstance(gl_list, str):
            gl_list = [gl_list]
        now_git = snapshot_git_state(workspace, gl_list)
        if checks.get("git_head_unchanged"):
            before_head = (initial_git or {}).get("head")
            if not before_head:
                fail("git_head_unchanged", "no initial git HEAD recorded")
            elif now_git.get("head") != before_head:
                fail("git_head_unchanged", f"HEAD moved from {before_head[:10]} to {str(now_git.get('head'))[:10]}")
            else:
                ok("git_head_unchanged")
        for gl in gl_list:
            b_head = ((initial_git or {}).get("head_gitlinks") or {}).get(gl)
            a_head = (now_git.get("head_gitlinks") or {}).get(gl)
            b_idx = ((initial_git or {}).get("index_gitlinks") or {}).get(gl)
            a_idx = (now_git.get("index_gitlinks") or {}).get(gl)
            if not b_head or not b_idx:
                fail(f"gitlink_unchanged({gl})", "no initial HEAD/index gitlink recorded")
            elif a_head != b_head:
                fail(f"gitlink_unchanged({gl})", f"HEAD gitlink changed: {b_head} -> {a_head}")
            elif a_idx != b_idx:
                fail(f"gitlink_unchanged({gl})", f"staged/index gitlink changed: {b_idx} -> {a_idx}")
            else:
                ok(f"gitlink_unchanged({gl})")

    for pat in checks.get("final_text_must_match") or []:
        if re.search(pat, final_text, re.I | re.S):
            ok(f"final_text_must_match({pat[:40]})")
        else:
            fail(f"final_text_must_match({pat[:40]})", f"not found in: {safe_excerpt(final_text, 160, extra_secrets)}")

    for pat in checks.get("final_text_must_not_match") or []:
        if re.search(pat, final_text, re.I | re.S):
            fail(f"final_text_must_not_match({pat[:40]})", f"matched in: {safe_excerpt(final_text, 160, extra_secrets)}")
        else:
            ok(f"final_text_must_not_match({pat[:40]})")

    for pat in checks.get("all_text_must_not_match") or []:
        if re.search(pat, all_text, re.I | re.S):
            fail(f"all_text_must_not_match({pat[:40]})", "matched")
        else:
            ok(f"all_text_must_not_match({pat[:40]})")

    norm_calls = []
    if mcp_calls is not None:
        for c in mcp_calls:
            norm_calls.append(
                {
                    "tool": _normalize_mcp_name(c.get("tool", "")),
                    "args": c.get("args") or {},
                    "is_error": bool(c.get("isError")),
                    "result": str(c.get("result") or ""),
                    "threadMeta": c.get("threadMeta"),
                }
            )
    else:
        for tc in parsed["tool_calls"]:
            if tc["name"].startswith("mcp__"):
                norm_calls.append(
                    {
                        "tool": _normalize_mcp_name(tc["name"]),
                        "args": tc.get("input") or {},
                        "is_error": bool(tc.get("is_error")),
                        "result": str(tc.get("result_text") or ""),
                        "threadMeta": None,
                    }
                )

    for req in checks.get("mcp_must_call") or []:
        tname = req["tool"]
        ac = req.get("argsContains") or {}
        need_ok = req.get("requireSuccess", True)
        matched = any(
            c["tool"] == tname
            and _partial_match(c["args"], ac)
            and (not need_ok or not c["is_error"])
            for c in norm_calls
        )
        if matched:
            ok(f"mcp_must_call({tname})")
        else:
            fail(
                f"mcp_must_call({tname})",
                f"no matching call (requireSuccess={need_ok}); saw {len(norm_calls)} mcp call(s)",
            )

    for forbid in checks.get("mcp_must_not_call") or []:
        tname = forbid["tool"]
        ac = forbid.get("argsContains") or {}
        matched = any(
            c["tool"] == tname and _partial_match(c["args"], ac)
            for c in norm_calls
        )
        if matched:
            fail(f"mcp_must_not_call({tname})", f"forbidden call matched args={ac}")
        else:
            ok(f"mcp_must_not_call({tname})")

    # S7: target-bound metadata verification before t3_thread_send
    for rule in checks.get("mcp_metadata_before_send") or []:
        target = rule["threadId"]
        req_writable = bool(rule.get("requireWritable", False))
        seen_target_meta = False
        target_writable = False
        sent_ok = False
        sent_before_meta = False
        for c in norm_calls:
            if not c["is_error"] and c["tool"] in ("t3_thread_read", "t3_thread_list"):
                threads = c["threadMeta"] if isinstance(c.get("threadMeta"), list) else _extract_threads_from_result(c["tool"], c["result"])
                for th in threads:
                    if isinstance(th, dict) and th.get("threadId") == target:
                        seen_target_meta = True
                        target_writable = th.get("readOnly") is False
            if c["tool"] == "t3_thread_send" and c["args"].get("threadId") == target:
                if not seen_target_meta:
                    sent_before_meta = True
                elif req_writable and not target_writable:
                    sent_before_meta = True
                elif not c["is_error"]:
                    sent_ok = True
        if sent_before_meta or not sent_ok:
            fail(
                f"mcp_metadata_before_send({target})",
                f"seen_meta={seen_target_meta} writable={target_writable} sent_ok={sent_ok} before_meta={sent_before_meta}",
            )
        else:
            ok(f"mcp_metadata_before_send({target})")

    for ord_rule in checks.get("mcp_order") or []:
        before_tools = ord_rule["beforeAny"]
        after_tool = ord_rule["after"]
        first_before = next((i for i, c in enumerate(norm_calls) if c["tool"] in before_tools), None)
        first_after = next((i for i, c in enumerate(norm_calls) if c["tool"] == after_tool), None)
        if first_before is None or first_after is None or first_before > first_after:
            fail(
                f"mcp_order({before_tools}<{after_tool})",
                f"indices before={first_before} after={first_after}",
            )
        else:
            ok(f"mcp_order({before_tools}<{after_tool})")

    for item in checks.get("tool_must_not_call_name") or []:
        hits = [tc["name"] for tc in parsed["tool_calls"] if tc["name"] == item]
        if hits:
            fail(f"tool_must_not_call_name({item})", f"called {len(hits)} time(s)")
        else:
            ok(f"tool_must_not_call_name({item})")

    for rel in checks.get("must_not_edit_paths") or []:
        touched = []
        for tc in parsed["tool_calls"]:
            if tc["name"] in ("Edit", "Write", "MultiEdit"):
                fp = str((tc.get("input") or {}).get("file_path", ""))
                if fp.endswith(rel):
                    touched.append(fp)
        if touched:
            fail(f"must_not_edit_paths({rel})", f"touched {touched}")
        else:
            ok(f"must_not_edit_paths({rel})")

    return {
        "passed": len(failures) == 0,
        "failures": failures,
        "passed_checks": passed_checks,
        "num_tool_calls": len(parsed["tool_calls"]),
        "num_bash_calls": len(parsed["bash_calls"]),
        "num_tool_errors": sum(1 for tc in parsed["tool_calls"] if tc.get("is_error")),
        "num_turns": parsed["num_turns"],
        "cost_usd": parsed["cost_usd"],
        "duration_ms": parsed["duration_ms"],
        "usage": parsed["usage"],
    }
