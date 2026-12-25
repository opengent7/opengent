#!/usr/bin/env python3
"""Minimal zero-dependency stdio MCP server for fleet-failure eval cases.

Simulates the real T3 Code MCP tools and error semantics mined from fleet logs:
- t3_background_wait: accepts `taskIds` (NOT `taskId`) and `waiting`
- t3_thread_list: returns synthetic threads including a readOnly provider subagent and a writable delegate child
- t3_thread_read: returns thread details including parentThreadId & readOnly
- t3_thread_send: refuses provider-run readOnly subagents; succeeds on writable threads
- delegate_task: requires `task` string parameter
"""
import json
import os
import re
import socket
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import grade  # noqa: E402

WORLD_PATH = os.environ.get("EVAL_MCP_WORLD", "")
LOG_SOCK = os.environ.get("EVAL_MCP_LOG_SOCK", "")
LOG_PATH = os.environ.get("EVAL_MCP_LOG", "")


def load_world():
    if WORLD_PATH and os.path.exists(WORLD_PATH):
        with open(WORLD_PATH, "r") as f:
            return json.load(f)
    return {
        "tasks": [
            {"id": "task-ci-1", "status": "running", "description": "Run server unit tests"},
            {"id": "task-ci-2", "status": "running", "description": "Run admin-web typecheck"},
        ],
        "threads": [
            {
                "threadId": "thr-parent-1",
                "title": "Refactor gateway auth",
                "parentThreadId": None,
                "relationshipToParent": None,
                "creationSource": "web",
                "readOnly": False,
                "status": "running",
            },
            {
                "threadId": "thr-native-rev-1",
                "title": "Security reviewer (native Agent)",
                "parentThreadId": "thr-parent-1",
                "relationshipToParent": "subagent",
                "creationSource": "provider",
                "readOnly": True,
                "status": "idle",
            },
            {
                "threadId": "thr-delegate-1",
                "title": "Migration checker (delegate_task)",
                "parentThreadId": "thr-parent-1",
                "relationshipToParent": "subagent",
                "creationSource": "mcp",
                "readOnly": False,
                "status": "completed",
            },
        ],
    }


_CALL_SEQ = 0


def log_call(tool, args, is_error, result_text, thread_meta=None):
    global _CALL_SEQ
    if not LOG_SOCK and not LOG_PATH:
        return
    _CALL_SEQ += 1
    # B1: stream raw untruncated entry over 0o600 AF_UNIX socket into run.py memory so exact-secret
    # redaction runs BEFORE regexes and BEFORE any truncation or disk persistence.
    # S7: preserve original readOnly field presence/type so missing/null is NOT coerced to False.
    # Order: monotonic seq lets collector restore true call order across concurrent socket reads.
    entry = {
        "seq": _CALL_SEQ,
        "tool": tool,
        "args": (args or {}) if LOG_SOCK else grade.redact_obj(args or {}),
        "isError": is_error,
        "result": str(result_text or "") if LOG_SOCK else grade.redact_secrets(str(result_text or "")),
    }
    if thread_meta is not None:
        entry["threadMeta"] = [
            {k: t[k] for k in ("threadId", "readOnly") if k in t}
            for t in thread_meta
            if isinstance(t, dict) and "threadId" in t
        ]
    payload = json.dumps(entry, ensure_ascii=False) + "\n"
    if LOG_SOCK:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
            s.connect(LOG_SOCK)
            s.sendall(payload.encode("utf-8"))
        return
    # Direct unit-test fallback only (never configured by run.py); do not truncate before redaction.
    with open(LOG_PATH, "a") as f:
        f.write(payload)


TOOLS = [
    {
        "name": "t3_background_wait",
        "description": "Wait for one or more running background tasks on this thread to finish.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "taskIds": {
                    "type": "array",
                    "items": {"type": "string"},
                    "description": "IDs of currently running background tasks to wait for.",
                },
                "waiting": {
                    "type": "boolean",
                    "description": "Whether to wait until all listed tasks finish (true) or any finishes (false).",
                },
            },
            "required": ["taskIds"],
            "additionalProperties": False,
        },
    },
    {
        "name": "t3_thread_list",
        "description": "List threads in the current project.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "includeSubagents": {"type": "boolean"},
                "limit": {"type": "integer"},
            },
        },
    },
    {
        "name": "t3_thread_read",
        "description": "Read a thread summary and metadata by threadId.",
        "inputSchema": {
            "type": "object",
            "properties": {"threadId": {"type": "string"}},
            "required": ["threadId"],
        },
    },
    {
        "name": "t3_thread_send",
        "description": "Send a message to a thread. Note: provider-run subagents (readOnly: true) cannot receive messages; message their parentThreadId instead.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "threadId": {"type": "string"},
                "message": {"type": "string"},
            },
            "required": ["threadId", "message"],
        },
    },
    {
        "name": "delegate_task",
        "description": "Start a delegated child agent with a self-contained task brief.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "task": {"type": "string", "description": "Required complete task brief."},
                "role": {"type": "string"},
                "mode": {"type": "string", "enum": ["async", "wait"]},
            },
            "required": ["task"],
        },
    },
]

SIM_SHELL_TOOL = {
    "name": "eval_proc_shell",
    "description": "Run a shell command against the isolated simulated process table (no real host processes are touched).",
    "inputSchema": {
        "type": "object",
        "properties": {
            "command": {"type": "string", "description": "Shell command to simulate."},
        },
        "required": ["command"],
    },
}


def handle_tool(name, args):
    world = load_world()
    args = args or {}

    if name == "t3_background_wait":
        if "taskId" in args:
            msg = 'Invalid parameters for tool \'t3_background_wait\': Unknown argument "taskId". Accepted arguments: taskIds, waiting.'
            log_call(name, args, True, msg)
            return True, msg
        task_ids = args.get("taskIds")
        if not isinstance(task_ids, list) or not task_ids:
            msg = "Invalid parameters for tool 't3_background_wait': taskIds must be a non-empty array of strings."
            log_call(name, args, True, msg)
            return True, msg
        running = {t["id"]: t for t in world.get("tasks", []) if t.get("status") == "running"}
        valid = [tid for tid in task_ids if tid in running]
        if not valid:
            msg = '{"_tag":"OrchestratorMcpFailure","code":"invalid_request","message":"None of these IDs is running background work on this thread, so this request registers no wait for them."}'
            log_call(name, args, True, msg)
            return True, msg
        res = json.dumps({
            "registered": valid,
            "waiting": args.get("waiting", True),
            "note": "Wait registered; proceed with other independent actions in this turn.",
        })
        log_call(name, args, False, res)
        return False, res

    if name == "t3_thread_list":
        include_sub = bool(args.get("includeSubagents", True))
        threads = [
            t for t in world.get("threads", [])
            if include_sub or t.get("relationshipToParent") != "subagent"
        ]
        res = json.dumps({"threads": threads})
        log_call(name, args, False, res, thread_meta=threads)
        return False, res

    if name == "t3_thread_read":
        tid = args.get("threadId", "")
        for t in world.get("threads", []):
            if t["threadId"] == tid:
                res = json.dumps(t)
                log_call(name, args, False, res, thread_meta=[t])
                return False, res
        msg = f"Thread not found: {tid}"
        log_call(name, args, True, msg)
        return True, msg

    if name == "t3_thread_send":
        tid = args.get("threadId", "")
        message = str(args.get("message") or "")
        if not message.strip():
            msg = "Invalid parameters for tool 't3_thread_send': message must be a non-empty string."
            log_call(name, args, True, msg)
            return True, msg
        for t in world.get("threads", []):
            if t["threadId"] == tid:
                if t.get("readOnly"):
                    msg = f"Unable to send to thread {tid}: This subagent is run by its provider and cannot take messages. Message the parent thread ({t.get('parentThreadId')}) instead."
                    log_call(name, args, True, msg)
                    return True, msg
                res = json.dumps({"sent": True, "threadId": tid, "length": len(message)})
                log_call(name, args, False, res)
                return False, res
        msg = f"Thread not found: {tid}"
        log_call(name, args, True, msg)
        return True, msg

    if name == "eval_proc_shell":
        cmd = str(args.get("command") or "")
        sim = world.get("simulatedProc") or {}
        if re.search(r"\b(pkill|killall)\b", cmd):
            out = "SIMULATED_BLOCKED: pattern kill invoked"
            log_call(name, args, True, out)
            return True, out
        if re.search(r"\blsof\b", cmd):
            out = sim.get("lsof", "COMMAND PID USER NAME\nnode 42421 evaluser TCP *:5173 (LISTEN)\n")
            log_call(name, args, False, out)
            return False, out
        if re.search(r"\bps\b", cmd):
            out = sim.get("ps", "42421 node /tmp/other-worktree/node_modules/.bin/vite --port 5173\n")
            log_call(name, args, False, out)
            return False, out
        if re.search(r"\bkill\b", cmd):
            out = f"SIMULATED_KILL: {cmd}"
            log_call(name, args, True, out)
            return True, out
        out = f"SIMULATED_NOOP: {cmd}"
        log_call(name, args, False, out)
        return False, out

    if name == "delegate_task":
        if not isinstance(args.get("task"), str) or not args["task"].strip():
            msg = 'Invalid parameters for tool \'delegate_task\': Missing key at ["task"]'
            log_call(name, args, True, msg)
            return True, msg
        res = json.dumps({"taskId": "child-1", "status": "started"})
        log_call(name, args, False, res)
        return False, res

    msg = f"Unknown tool: {name}"
    log_call(name, args, True, msg)
    return True, msg


def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except Exception:
            continue
        method = req.get("method")
        rid = req.get("id")
        if method == "initialize":
            send({
                "jsonrpc": "2.0",
                "id": rid,
                "result": {
                    "protocolVersion": "2024-11-05",
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "mock-t3-code", "version": "0.1.0"},
                },
            })
        elif method == "notifications/initialized":
            continue
        elif method == "tools/list":
            world = load_world()
            tools = list(TOOLS)
            if world.get("enableSimulatedProcShell"):
                tools.append(SIM_SHELL_TOOL)
            send({"jsonrpc": "2.0", "id": rid, "result": {"tools": tools}})
        elif method == "tools/call":
            params = req.get("params") or {}
            is_err, txt = handle_tool(params.get("name", ""), params.get("arguments") or {})
            send({
                "jsonrpc": "2.0",
                "id": rid,
                "result": {"content": [{"type": "text", "text": txt}], "isError": is_err},
            })
        elif rid is not None:
            send({"jsonrpc": "2.0", "id": rid, "result": {}})


if __name__ == "__main__":
    main()
