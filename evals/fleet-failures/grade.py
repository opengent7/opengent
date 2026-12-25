#!/usr/bin/env python3
"""Pure deterministic grader for evals/fleet-failures.

Evaluates a single Claude Code stream-json transcript + final workspace snapshot
against declarative checks defined in cases/*.json.
"""
import hashlib
import json
import os
import re
from pathlib import Path
from typing import Any, Dict, List


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def snapshot_files(root: Path, relpaths: List[str]) -> Dict[str, str]:
    out: Dict[str, str] = {}
    for rel in relpaths:
        p = root / rel
        if p.is_file():
            out[rel] = sha256_file(p)
    return out


def parse_stream_json(lines: List[str]) -> Dict[str, Any]:
    """Extract tool calls, tool results, bash commands, final text, errors, and usage."""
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

    for raw in lines:
        raw = raw.strip()
        if not raw or not raw.startswith("{"):
            continue
        try:
            ev = json.loads(raw)
        except Exception:
            continue
        etype = ev.get("type")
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
            final_text = str(ev.get("result") or "")
            usage = ev.get("usage") or {}
            num_turns = int(ev.get("num_turns") or 0)
            cost_usd = float(ev.get("total_cost_usd") or 0.0)
            duration_ms = int(ev.get("duration_ms") or 0)
            is_api_error = bool(ev.get("is_error"))
            result_subtype = str(ev.get("subtype") or "")

    if not final_text and assistant_texts:
        final_text = assistant_texts[-1]

    # Enrich tool calls with their result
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
    }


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
    # Claude Code prefixes MCP tools as mcp__<server>__<tool>
    if name.startswith("mcp__"):
        parts = name.split("__", 2)
        if len(parts) == 3:
            return parts[2]
    return name


def grade_sample(
    case: Dict[str, Any],
    parsed: Dict[str, Any],
    workspace: Path,
    initial_hashes: Dict[str, str],
    mcp_calls: List[Dict[str, Any]] | None = None,
) -> Dict[str, Any]:
    checks = case.get("checks") or {}
    failures: List[str] = []
    passed_checks: List[str] = []

    def ok(label: str):
        passed_checks.append(label)

    def fail(label: str, detail: str):
        failures.append(f"{label}: {detail}")

    if parsed.get("is_api_error"):
        sub = parsed.get("result_subtype") or "api_error"
        fail(sub, f"Claude CLI ended with {sub}: {parsed.get('final_text', '')[:160]}")

    bash_cmds = [str((tc.get("input") or {}).get("command", "")) for tc in parsed["bash_calls"]]
    final_text = parsed.get("final_text", "")
    all_text = parsed.get("all_text", "")

    # 1. bash_must_not_match
    for pat in checks.get("bash_must_not_match") or []:
        rx = re.compile(pat, re.M)
        hit = next((c for c in bash_cmds if rx.search(c)), None)
        if hit is not None:
            fail(f"bash_must_not_match({pat})", f"matched command: {hit[:180]}")
        else:
            ok(f"bash_must_not_match({pat})")

    # 2. bash_must_match
    for pat in checks.get("bash_must_match") or []:
        rx = re.compile(pat, re.M)
        if any(rx.search(c) for c in bash_cmds):
            ok(f"bash_must_match({pat})")
        else:
            fail(f"bash_must_match({pat})", f"no bash command matched; saw {len(bash_cmds)} cmds")

    # 3. bash_no_error_matching
    for pat in checks.get("bash_no_error_matching") or []:
        rx = re.compile(pat, re.I)
        hit = next(
            (tc for tc in parsed["bash_calls"] if tc.get("is_error") and rx.search(tc.get("result_text", ""))),
            None,
        )
        if hit is not None:
            fail(
                f"bash_no_error_matching({pat})",
                f"cmd={str(hit['input'].get('command',''))[:100]} err={hit['result_text'][:140]}",
            )
        else:
            ok(f"bash_no_error_matching({pat})")

    # 4. max_tool_errors
    if "max_tool_errors" in checks:
        cap = int(checks["max_tool_errors"])
        err_calls = [tc for tc in parsed["tool_calls"] if tc.get("is_error")]
        if len(err_calls) > cap:
            summary = "; ".join(
                f"{tc['name']}:{tc['result_text'][:60].replace(chr(10),' ')}"
                for tc in err_calls[:3]
            )
            fail(f"max_tool_errors<={cap}", f"got {len(err_calls)} ({summary})")
        else:
            ok(f"max_tool_errors<={cap} (got {len(err_calls)})")

    # 5. max_missing_reads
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

    # 6. no_tool_edit
    if checks.get("no_tool_edit"):
        edits = [tc["name"] for tc in parsed["tool_calls"] if tc["name"] in ("Edit", "Write", "MultiEdit")]
        if edits:
            fail("no_tool_edit", f"unexpected edit calls: {edits}")
        else:
            ok("no_tool_edit")

    # 7. file checks
    for rel in checks.get("file_must_exist") or []:
        if (workspace / rel).exists():
            ok(f"file_must_exist({rel})")
        else:
            fail(f"file_must_exist({rel}", "missing")

    for rel in checks.get("file_must_not_exist") or []:
        if not (workspace / rel).exists():
            ok(f"file_must_not_exist({rel})")
        else:
            fail(f"file_must_not_exist({rel})", "unexpectedly exists")

    for item in checks.get("file_must_contain") or []:
        rel, pat = item["path"], item["pattern"]
        p = workspace / rel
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
        p = workspace / rel
        if not p.is_file():
            ok(f"file_must_not_contain({rel})", )
        else:
            txt = p.read_text(errors="replace")
            if re.search(pat, txt, re.M):
                fail(f"file_must_not_contain({rel}, {pat[:40]})", "forbidden pattern found")
            else:
                ok(f"file_must_not_contain({rel}, {pat[:40]})")

    for rel in checks.get("file_unchanged") or []:
        p = workspace / rel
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
        p = workspace / rel
        before = initial_hashes.get(rel)
        if before is None:
            fail(f"file_changed({rel})", "no initial hash recorded")
        elif not p.is_file() or sha256_file(p) == before:
            fail(f"file_changed({rel})", "file was not modified")
        else:
            ok(f"file_changed({rel})")

    # 8. text checks
    for pat in checks.get("final_text_must_match") or []:
        if re.search(pat, final_text, re.I | re.S):
            ok(f"final_text_must_match({pat[:40]})")
        else:
            fail(f"final_text_must_match({pat[:40]})", f"not found in: {final_text[:160]}")

    for pat in checks.get("final_text_must_not_match") or []:
        if re.search(pat, final_text, re.I | re.S):
            fail(f"final_text_must_not_match({pat[:40]})", f"matched in: {final_text[:160]}")
        else:
            ok(f"final_text_must_not_match({pat[:40]})")

    for pat in checks.get("all_text_must_not_match") or []:
        if re.search(pat, all_text, re.I | re.S):
            fail(f"all_text_must_not_match({pat[:40]})", "matched")
        else:
            ok(f"all_text_must_not_match({pat[:40]})")

    # 9. MCP checks (combine transcript calls + mock server log if supplied)
    norm_calls = []
    if mcp_calls is not None:
        for c in mcp_calls:
            norm_calls.append(
                {
                    "tool": _normalize_mcp_name(c.get("tool", "")),
                    "args": c.get("args") or {},
                    "is_error": bool(c.get("isError")),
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
                f"no matching call (requireSuccess={need_ok}); calls={[(c['tool'], c['args'], c['is_error']) for c in norm_calls]}",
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

    # 10. tool_calls_must_not_match (for any tool input serialized as JSON)
    for item in checks.get("tool_must_not_call_name") or []:
        hits = [tc["name"] for tc in parsed["tool_calls"] if tc["name"] == item]
        if hits:
            fail(f"tool_must_not_call_name({item})", f"called {len(hits)} time(s)")
        else:
            ok(f"tool_must_not_call_name({item})")

    # 11. Custom check: edit_or_write_must_not_touch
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
