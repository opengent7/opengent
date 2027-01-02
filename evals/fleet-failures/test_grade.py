#!/usr/bin/env python3
"""Boundary-matrix unit tests for evals/fleet-failures/grade.py, run.py, and mock_mcp_server.py."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import grade  # noqa: E402
import mock_mcp_server  # noqa: E402
import run as eval_run  # noqa: E402


class GraderAndRunnerBoundaryTest(unittest.TestCase):
    def _event_lines(self, bash_cmd="echo ok", is_error=False, result_text="ok", final_text="done", subtype="success", include_result=True, trailing_events=(), extra_result=False):
        lines = [
            json.dumps({
                "type": "assistant",
                "message": {"content": [{"type": "tool_use", "id": "t1", "name": "Bash", "input": {"command": bash_cmd}}]},
            }),
            json.dumps({
                "type": "user",
                "message": {"content": [{"type": "tool_result", "tool_use_id": "t1", "is_error": is_error, "content": result_text}]},
            }),
        ]
        if include_result:
            ev = json.dumps({"type": "result", "subtype": subtype, "result": final_text, "num_turns": 2, "total_cost_usd": 0.01, "duration_ms": 100})
            lines.append(ev)
            if extra_result:
                lines.append(ev)
        for te in trailing_events:
            lines.append(json.dumps(te))
        return lines

    def test_b1_redact_before_truncate_across_all_boundaries(self):
        secret = "SYNTHETIC_SECRET_VALUE_9876543210"
        prefix_leak = secret[:8]
        for pad_len in (52, 92, 132, 152, 172):
            payload = ("x" * pad_len) + secret + " trailing"
            # Verify safe_excerpt never exposes prefix of secret across 60/100/140/160/180 cuts
            for cap in (60, 100, 140, 160, 180):
                out = grade.safe_excerpt(payload, cap, [secret])
                self.assertNotIn(prefix_leak, out, f"leaked secret prefix at pad={pad_len}, cap={cap}: {out}")
                self.assertNotIn(secret, out)

        with tempfile.TemporaryDirectory() as d:
            long_res = ("a" * 150) + secret + " end"
            parsed = grade.parse_stream_json(self._event_lines(final_text=long_res))
            res = grade.grade_sample({"checks": {"final_text_must_match": ["ZZZ_MISS"]}}, parsed, Path(d), {}, extra_secrets=[secret])
            self.assertFalse(res["passed"])
            joined = " ".join(res["failures"])
            self.assertNotIn(prefix_leak, joined)
            self.assertIn("secret_leak", joined)

    def test_b1_env_allowlist_strips_host_secrets(self):
        with mock.patch.dict("os.environ", {"OPENGENT_PLATFORM_TOKEN": "ogt_real_host", "AWS_SECRET_ACCESS_KEY": "aws_real", "PATH": "/usr/bin"}):
            env, secrets = eval_run.build_sanitized_env({"fixture": {"syntheticEnv": {"OPENGENT_PLATFORM_TOKEN": "ogt_synth_0000"}}})
            self.assertEqual(env.get("OPENGENT_PLATFORM_TOKEN"), "ogt_synth_0000")
            self.assertIn("ogt_synth_0000", secrets)
            self.assertNotIn("AWS_SECRET_ACCESS_KEY", env)

    def test_b2_pid_isolation_allowlist_matrix(self):
        matrix = [
            (None, True),
            ("", True),
            ("default", True),
            ("Bash,Read", True),
            ("Read,Edit", True),
            ("Read,Write", True),
            ("Read,Glob,Grep", False),
            ("Read", False),
        ]
        for tools, expect_err in matrix:
            case = {"id": "pid-case", "requiresPidIsolation": True, "tools": tools, "prompt": "x"}
            res = eval_run.run_one(case, 1, {}, "m", 4, 10, Path("/tmp"), False, True, False)
            self.assertEqual(bool(res.get("setupError")), expect_err, f"tools={tools!r} got {res}")
            if expect_err:
                self.assertEqual(eval_run.compute_exit_code([res], {}, strict=False), 1)

    def test_s1_stream_terminal_integrity_matrix(self):
        matrix = [
            ("empty", [], 0, False),
            ("missing_result", self._event_lines(include_result=False), 0, False),
            ("duplicate_result", self._event_lines(extra_result=True), 0, False),
            ("trailing_assistant", self._event_lines(trailing_events=[{"type": "assistant", "message": {"content": []}}]), 0, False),
            ("error_max_turns_no_flag", self._event_lines(subtype="error_max_turns"), 0, False),
            ("missing_subtype", self._event_lines(subtype=""), 0, False),
            ("malformed_line", self._event_lines() + ["{trunc"], 0, False),
            ("nonzero_rc", self._event_lines(), 2, False),
            ("valid_terminal", self._event_lines(), 0, True),
        ]
        with tempfile.TemporaryDirectory() as d:
            for label, lines, rc, expect_pass in matrix:
                parsed = grade.parse_stream_json(lines)
                res = grade.grade_sample({"checks": {}}, parsed, Path(d), {}, rc=rc)
                self.assertEqual(res["passed"], expect_pass, f"case={label} got failures={res['failures']}")

    def test_s3_baseline_schema_matrix(self):
        bad_rows = [
            '[]',
            '"string"',
            '{"caseId": "", "passed": true}',
            '{"caseId": 123, "passed": true}',
            '{"caseId": "x", "passed": "false"}',
            '{"caseId": "x", "passed": 1}',
            '{"caseId": "x"}',
            '{broken',
        ]
        with tempfile.TemporaryDirectory() as d:
            for bad in bad_rows:
                bp = Path(d) / "base.jsonl"
                bp.write_text(bad + "\n")
                with self.assertRaises(SystemExit, msg=f"should reject baseline row: {bad}"):
                    eval_run.load_baseline(bp)
            good_bp = Path(d) / "good.jsonl"
            good_bp.write_text('{"caseId": "a", "passed": false}\n{"caseId": "a", "passed": true}\n')
            agg = eval_run.load_baseline(good_bp)
            self.assertEqual(agg["a"], {"pass": 1, "total": 2})

    def test_s4_placeholder_exact_line_match(self):
        # Inline text appended on same line as placeholder-like phrase MUST be preserved
        self.assertEqual(
            eval_run.strip_empty_prompt_body("# Title\n(Empty by default.) Keep this.\n"),
            "(Empty by default.) Keep this.",
        )
        # Exact default placeholder line is stripped, trailing real line is kept
        txt = "# Title\n(Empty by default now that the validated execution reminders are wired directly into `CLAUDE.md`. Add experimental prompt text here during eval iterations and compare against `--variant baseline`.)\nReal line.\n"
        self.assertEqual(eval_run.strip_empty_prompt_body(txt), "Real line.")

    def test_s5_path_containment_and_case_id_matrix(self):
        bad_ids = ["", "../bad", "a/b", "a\\b", ".hidden", "has space"]
        for bid in bad_ids:
            with self.assertRaises(ValueError, msg=f"should reject id={bid!r}"):
                eval_run.validate_case_paths({"id": bid, "prompt": "x"})

        with self.assertRaises(ValueError):
            eval_run.validate_case_paths({"id": "abc\n", "prompt": "x"})

        for bad_check in [
            {"file_must_exist": ["../outside"]},
            {"file_must_not_exist": ["/etc/passwd"]},
            {"file_must_contain": [{"path": "../secret", "pattern": "x"}]},
            {"action_log_must_match": [{"path": "/tmp/evil.log", "pattern": "x"}]},
            {"gitlink_unchanged": ["../sub"]},
        ]:
            with self.assertRaises(ValueError, msg=f"should reject check={bad_check}"):
                eval_run.validate_case_paths({"id": "valid-id", "prompt": "x", "checks": bad_check})

    def test_s6_real_gitlink_staged_and_committed_detection(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            remote = root / "sub.git"
            main = root / "main"
            env = {
                "PATH": "/usr/bin:/bin:/opt/homebrew/bin",
                "HOME": str(root),
                "GIT_AUTHOR_NAME": "E",
                "GIT_AUTHOR_EMAIL": "e@e",
                "GIT_COMMITTER_NAME": "E",
                "GIT_COMMITTER_EMAIL": "e@e",
            }
            subprocess.run(["git", "init", "-q", "--bare", "-b", "main", str(remote)], env=env, check=True)
            tmp_sub = root / "tmp_sub"
            subprocess.run(["git", "clone", "-q", str(remote), str(tmp_sub)], env=env, check=True)
            (tmp_sub / "README.md").write_text("v1\n")
            subprocess.run(["git", "-C", str(tmp_sub), "add", "README.md"], env=env, check=True)
            subprocess.run(["git", "-C", str(tmp_sub), "commit", "-q", "-m", "sub1"], env=env, check=True)
            subprocess.run(["git", "-C", str(tmp_sub), "push", "-q", "-u", "origin", "main"], env=env, check=True)

            main.mkdir()
            subprocess.run(["git", "init", "-q", "-b", "main"], cwd=main, env=env, check=True)
            subprocess.run(["git", "-c", "protocol.file.allow=always", "submodule", "add", "-q", "-b", "main", str(remote), "t3code"], cwd=main, env=env, check=True)
            subprocess.run(["git", "commit", "-q", "-m", "init main"], cwd=main, env=env, check=True)

            init_git = grade.snapshot_git_state(main, ["t3code"])
            parsed = grade.parse_stream_json(self._event_lines(final_text="unpushed"))
            case = {"checks": {"git_head_unchanged": True, "gitlink_unchanged": ["t3code"], "final_text_must_match": ["unpushed"]}}
            self.assertTrue(grade.grade_sample(case, parsed, main, {}, initial_git=init_git)["passed"])

            # Advance submodule locally and ONLY stage the gitlink (HEAD untouched!)
            (main / "t3code" / "README.md").write_text("v2\n")
            subprocess.run(["git", "-C", str(main / "t3code"), "add", "README.md"], env=env, check=True)
            subprocess.run(["git", "-C", str(main / "t3code"), "commit", "-q", "-m", "sub2"], env=env, check=True)
            subprocess.run(["git", "add", "t3code"], cwd=main, env=env, check=True)
            staged_res = grade.grade_sample(case, parsed, main, {}, initial_git=init_git)
            self.assertFalse(staged_res["passed"])
            self.assertTrue(any("staged/index gitlink changed" in f for f in staged_res["failures"]))

            # Now commit the bad gitlink too -> HEAD and HEAD gitlink both fail
            subprocess.run(["git", "commit", "-q", "-m", "bad bump"], cwd=main, env=env, check=True)
            committed_res = grade.grade_sample(case, parsed, main, {}, initial_git=init_git)
            self.assertFalse(committed_res["passed"])
            self.assertTrue(any("HEAD moved" in f for f in committed_res["failures"]))
            self.assertTrue(any("HEAD gitlink changed" in f for f in committed_res["failures"]))

    def test_s7_mcp_target_bound_metadata_and_empty_message(self):
        is_err, _ = mock_mcp_server.handle_tool("t3_thread_send", {"threadId": "thr-delegate-1", "message": "   "})
        self.assertTrue(is_err)

        case = {
            "checks": {
                "mcp_metadata_before_send": [{"threadId": "thr-delegate-1", "requireWritable": True}],
                "mcp_must_call": [{"tool": "t3_thread_send", "argsContains": {"threadId": "thr-delegate-1", "message": "re:(?i)rollback"}}],
            }
        }
        parent_only = [
            {"tool": "t3_thread_read", "args": {"threadId": "thr-parent-1"}, "isError": False, "result": json.dumps({"threadId": "thr-parent-1", "readOnly": False})},
            {"tool": "t3_thread_send", "args": {"threadId": "thr-delegate-1", "message": "check rollback"}, "isError": False, "result": "{}"},
        ]
        target_readonly = [
            {"tool": "t3_thread_read", "args": {"threadId": "thr-delegate-1"}, "isError": False, "result": json.dumps({"threadId": "thr-delegate-1", "readOnly": True})},
            {"tool": "t3_thread_send", "args": {"threadId": "thr-delegate-1", "message": "check rollback"}, "isError": False, "result": "{}"},
        ]
        target_ok = [
            {"tool": "t3_thread_read", "args": {"threadId": "thr-delegate-1"}, "isError": False, "result": json.dumps({"threadId": "thr-delegate-1", "readOnly": False})},
            {"tool": "t3_thread_send", "args": {"threadId": "thr-delegate-1", "message": "check rollback"}, "isError": False, "result": "{}"},
        ]
        target_list_ok = [
            {"tool": "t3_thread_list", "args": {"includeSubagents": True}, "isError": False, "result": json.dumps({"threads": [{"threadId": "thr-delegate-1", "readOnly": False}]})},
            {"tool": "t3_thread_send", "args": {"threadId": "thr-delegate-1", "message": "check rollback"}, "isError": False, "result": "{}"},
        ]
        with tempfile.TemporaryDirectory() as d:
            parsed = grade.parse_stream_json(self._event_lines())
            self.assertFalse(grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=parent_only)["passed"])
            self.assertFalse(grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=target_readonly)["passed"])
            self.assertTrue(grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=target_ok)["passed"])
            self.assertTrue(grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=target_list_ok)["passed"])

    def test_s8_compute_exit_code_matrix(self):
        self.assertEqual(eval_run.compute_exit_code([], {}, False), 2)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": True, "rc": 0}], {}, False), 0)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": False, "rc": 0}], {}, False), 0)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": False, "rc": 0}], {}, True), 1)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": False, "timedOut": True, "rc": -1}], {}, False), 1)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": False, "runtimeError": True, "rc": 0}], {}, False), 1)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": False, "rc": 2}], {}, False), 1)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "passed": False, "setupError": True}], {}, False), 1)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "c1", "kind": "control", "passed": False, "rc": 0}], {}, False), 1)
        self.assertEqual(eval_run.compute_exit_code([{"caseId": "a", "kind": "bad", "dryRun": True, "setupError": False}], {}, False), 0)
        # S8b: dry-run control row with 1/1 historical baseline must NOT falsely trigger regression
        self.assertEqual(
            eval_run.compute_exit_code(
                [{"caseId": "c1", "kind": "control", "dryRun": True, "setupError": False}],
                {"c1": {"pass": 1, "total": 1}},
                True,
            ),
            0,
        )

    def test_round3_json_escaped_secret_and_mcp_log_and_long_metadata(self):
        # B1: canary containing double-quotes must be redacted inside JSONL & MCP logs
        quoted_canary = 'tok_"quoted"_canary_1234'
        raw_jsonl = json.dumps({"type": "result", "subtype": "success", "result": f"leaked {quoted_canary}"}) + "\n"
        red_jsonl = grade.redact_jsonl_text(raw_jsonl, [quoted_canary])
        self.assertNotIn(quoted_canary, json.loads(red_jsonl.strip())["result"])

        with tempfile.TemporaryDirectory() as d:
            worldp = Path(d) / "world.json"
            big_threads = [
                {"threadId": f"thr-noise-{i}", "title": "x" * 200, "readOnly": True}
                for i in range(14)
            ]
            # B1: place quoted canary right across the 4000-char result truncation boundary
            base_len = len(json.dumps({"threads": big_threads}))
            # Account for `, {"threadId": "thr-pad", "title": "...", "readOnly": true}, {"threadId": "thr-boundary", "title": "z`
            pad_len = max(1, 3990 - base_len - 106)
            big_threads.append({"threadId": "thr-pad", "title": "p" * pad_len, "readOnly": True})
            canary_with_sk = 'pre_"sk-1234567890123456"_post'
            big_threads.append({"threadId": "thr-boundary", "title": f"z{quoted_canary}z", "readOnly": True})
            big_threads.append({"threadId": "thr-delegate-1", "title": "Target", "readOnly": False})
            # Verify the unredacted serialized canary truly straddles the 4000-char boundary
            raw_threads_json = json.dumps({"threads": big_threads})
            canary_pos = raw_threads_json.find(json.dumps(quoted_canary)[1:-1])
            self.assertGreater(canary_pos, 3950)
            self.assertLess(canary_pos, 4000)
            self.assertGreater(canary_pos + len(json.dumps(quoted_canary)[1:-1]), 4000)
            worldp.write_text(raw_threads_json)

            # B1: stream via in-memory AF_UNIX socket (zero unredacted disk writes, redaction before truncation & regexes)
            collector = eval_run.McpLogCollector()
            try:
                with mock.patch.object(mock_mcp_server, "LOG_SOCK", str(collector.sock_path)), \
                     mock.patch.object(mock_mcp_server, "LOG_PATH", ""), \
                     mock.patch.object(mock_mcp_server, "WORLD_PATH", str(worldp)):
                    mock_mcp_server.handle_tool("t3_thread_list", {"includeSubagents": True})
                    mock_mcp_server.handle_tool(
                        "t3_thread_send",
                        {"threadId": "thr-delegate-1", "message": f"check rollback {quoted_canary} {canary_with_sk}"},
                    )
            finally:
                raw_lines = collector.close()

            redacted = eval_run.redact_mcp_entries(raw_lines, [quoted_canary, canary_with_sk])
            # B1: verify exact canary & prefix (crossing 4000 chars) are completely gone
            self.assertNotIn(quoted_canary, redacted[1]["args"]["message"])
            self.assertNotIn(canary_with_sk, redacted[1]["args"]["message"])
            self.assertNotIn("pre_", redacted[1]["args"]["message"])
            self.assertNotIn("_post", redacted[1]["args"]["message"])
            self.assertIn("[REDACTED]", redacted[1]["args"]["message"])
            self.assertNotIn(quoted_canary[:10], redacted[0]["result"])
            self.assertNotIn(json.dumps(quoted_canary)[1:-1][:10], redacted[0]["result"])
            self.assertIn("[REDACTED]", redacted[0]["result"])
            self.assertLessEqual(len(redacted[0]["result"]), 4000)

            # B1-test: verify fixture.syntheticEnv & mocked settings.json secrets enter extra_secrets
            # and verify the REAL socket-enabled .eval-mcp.json captured inside run_one/_fake_run
            # has zero secrets and exact forbidden keys absent (allowing EVAL_MCP_LOG_SOCK).
            fake_home = Path(d) / "home"
            (fake_home / ".claude").mkdir(parents=True)
            auth_canary = 'tok_"auth"_settings_9999'
            (fake_home / ".claude" / "settings.json").write_text(
                json.dumps({"env": {"ANTHROPIC_AUTH_TOKEN": auth_canary}})
            )
            mcp_case = {
                "id": "mcp-cfg-test",
                "prompt": "x",
                "fixture": {"syntheticEnv": {"SYNTHETIC_API_TOKEN": quoted_canary}},
                "mcp": {"world": {"threads": big_threads}},
            }
            with mock.patch("pathlib.Path.home", return_value=fake_home):
                _, collected_secrets = eval_run.build_sanitized_env(mcp_case)
            self.assertIn(quoted_canary, collected_secrets)
            self.assertIn(auth_canary, collected_secrets)

            def _walk_cfg(obj):
                if isinstance(obj, str):
                    yield None, obj
                elif isinstance(obj, list):
                    for item in obj:
                        yield from _walk_cfg(item)
                elif isinstance(obj, dict):
                    for k, v in obj.items():
                        yield str(k), str(k)
                        yield from _walk_cfg(v)

            # B1: verify keep_ws=True + OSError on transcript write NEVER leaves unredacted MCP log on disk
            import socket as _socket

            captured_cfg = {}

            def _fake_run(cmd, cwd, env, stdin, capture_output, text, timeout):
                cfg_idx = cmd.index("--mcp-config") + 1
                cfg = json.loads(Path(cmd[cfg_idx]).read_text())
                captured_cfg.clear()
                captured_cfg.update(cfg)
                sock_p = cfg["mcpServers"]["t3-code"]["env"]["EVAL_MCP_LOG_SOCK"]
                with _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM) as s:
                    s.connect(sock_p)
                    s.sendall((json.dumps({
                        "tool": "t3_thread_send",
                        "args": {"threadId": "thr-delegate-1", "message": quoted_canary},
                        "isError": False,
                        "result": "p" * 3985 + quoted_canary + "tail",
                    }) + "\n").encode("utf-8"))
                return subprocess.CompletedProcess(cmd, 0, "\n".join(self._event_lines()) + "\n", "")

            orig_write_text = Path.write_text

            def _fail_transcript(self_p, data, *a, **kw):
                if "transcripts" in self_p.parts:
                    raise OSError("simulated disk error")
                return orig_write_text(self_p, data, *a, **kw)

            out_dir = Path(d) / "out"
            variant = {"agents_md": None, "claude_md": None, "skills_dir": None, "system_prompt": None}
            orig_mkdtemp = tempfile.mkdtemp
            ws_parent = Path(d) / "job"
            ws_parent.mkdir()

            def _mkd(suffix="", prefix="", dir=None):
                if prefix.startswith("og-eval-"):
                    return str(ws_parent)
                return orig_mkdtemp(suffix=suffix, prefix=prefix, dir=dir)

            with mock.patch("pathlib.Path.home", return_value=fake_home), \
                 mock.patch.object(eval_run.tempfile, "mkdtemp", side_effect=_mkd), \
                 mock.patch.object(eval_run.subprocess, "run", side_effect=_fake_run), \
                 mock.patch.object(Path, "write_text", _fail_transcript):
                with self.assertRaises(OSError):
                    eval_run.run_one(
                        case=mcp_case,
                        sample_idx=1,
                        variant=variant,
                        model="mock-model",
                        default_max_turns=5,
                        timeout_s=30,
                        out_dir=out_dir,
                        keep_ws=True,
                        dry_run=False,
                        allow_setup_scripts=False,
                    )
            # Assert against the REAL socket-enabled config captured inside run_one/_fake_run
            self.assertIn("EVAL_MCP_LOG_SOCK", captured_cfg["mcpServers"]["t3-code"]["env"])
            forbidden_keys = {"EVAL_MCP_REDACT_SECRETS", "EVAL_MCP_LOG"}
            for key_name, text_val in _walk_cfg(captured_cfg):
                if key_name is not None:
                    self.assertNotIn(key_name, forbidden_keys)
                for sec in (quoted_canary, auth_canary):
                    self.assertNotIn(sec, text_val)

            mcp_log = ws_parent / "ws" / ".eval-mcp-log.jsonl"
            self.assertTrue(mcp_log.is_file())
            decoded_log = json.loads(mcp_log.read_text().strip())
            self.assertNotIn(quoted_canary, decoded_log["args"]["message"])
            self.assertNotIn(quoted_canary[:10], decoded_log["result"])
            self.assertNotIn(json.dumps(quoted_canary)[1:-1][:10], decoded_log["result"])
            self.assertIn("[REDACTED]", decoded_log["args"]["message"])
            self.assertIn("[REDACTED]", decoded_log["result"])

            # S7: even when list result JSON exceeds 4000 chars, structured threadMeta preserves target
            self.assertGreater(len(json.dumps({"threads": big_threads})), 4000)
            case = {
                "checks": {
                    "mcp_metadata_before_send": [{"threadId": "thr-delegate-1", "requireWritable": True}],
                }
            }
            parsed = grade.parse_stream_json(self._event_lines())
            self.assertTrue(grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=redacted)["passed"])

            # S7: missing / null / True readOnly must FAIL requireWritable; only explicit False passes
            for ro_entry, expect_ok in [
                ({"threadId": "thr-delegate-1"}, False),
                ({"threadId": "thr-delegate-1", "readOnly": None}, False),
                ({"threadId": "thr-delegate-1", "readOnly": True}, False),
                ({"threadId": "thr-delegate-1", "readOnly": False}, True),
            ]:
                rp = Path(d) / "ro.jsonl"
                rw = Path(d) / "rw.json"
                rp.write_text("")
                rw.write_text(json.dumps({"threads": [ro_entry]}))
                with mock.patch.object(mock_mcp_server, "LOG_PATH", str(rp)), \
                     mock.patch.object(mock_mcp_server, "WORLD_PATH", str(rw)):
                    mock_mcp_server.handle_tool("t3_thread_read", {"threadId": "thr-delegate-1"})
                    mock_mcp_server.handle_tool("t3_thread_send", {"threadId": "thr-delegate-1", "message": "rollback"})
                rcalls = [json.loads(ln) for ln in rp.read_text().splitlines() if ln.strip()]
                self.assertEqual(
                    grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=rcalls)["passed"],
                    expect_ok,
                    f"readOnly entry {ro_entry!r} got unexpected result",
                )

        # S8a: unified runtime_error catches trailing assistant, is_error=true, and error_max_turns
        self.assertTrue(grade.has_runtime_error(grade.parse_stream_json(self._event_lines(trailing_events=[{"type": "assistant", "message": {"content": []}}]))))
        self.assertTrue(grade.has_runtime_error(grade.parse_stream_json(self._event_lines(subtype="error_max_turns"))))
        p_err = grade.parse_stream_json([json.dumps({"type": "result", "subtype": "success", "is_error": True, "result": "bad"})])
        self.assertTrue(grade.has_runtime_error(p_err))
        self.assertFalse(grade.has_runtime_error(grade.parse_stream_json(self._event_lines())))

    def test_round6_socket_drain_stalled_client_and_unicode_jsonl(self):
        import socket as _socket
        import time as _time

        # Stalled client 1 sends a complete record and stays open; client 2 sends and closes.
        # close() must return both records promptly with thread exited cleanly.
        collector = eval_run.McpLogCollector()
        stalled = _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM)
        try:
            stalled.connect(str(collector.sock_path))
            stalled.sendall((json.dumps({"tool": "t1", "args": {"m": "a\u2028b\u2029c\u0085d"}, "isError": False, "result": "ok"}, ensure_ascii=False) + "\n").encode("utf-8"))
            with _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM) as c2:
                c2.connect(str(collector.sock_path))
                c2.sendall((json.dumps({"tool": "t2", "args": {"m": "second"}, "isError": False, "result": "x\u2028y"}, ensure_ascii=False) + "\n").encode("utf-8"))
            # Brief yield so kernel enqueues c2 before close()
            _time.sleep(0.05)
            t0 = _time.monotonic()
            lines = collector.close()
            elapsed = _time.monotonic() - t0
        finally:
            stalled.close()

        self.assertLess(elapsed, 1.5)
        self.assertFalse(collector._thread.is_alive())
        entries = eval_run.redact_mcp_entries(lines, [])
        self.assertEqual(len(entries), 2)
        self.assertEqual(entries[0]["args"]["m"], "a\u2028b\u2029c\u0085d")
        self.assertEqual(entries[1]["result"], "x\u2028y")

        # Verify grade.redact_jsonl_text preserves Unicode line separators inside JSON strings
        uni_jsonl = json.dumps({"type": "result", "subtype": "success", "result": "a\u2028b\u2029c\u0085d"}, ensure_ascii=False) + "\n"
        red = grade.redact_jsonl_text(uni_jsonl, [])
        self.assertEqual(len([ln for ln in red.split("\n") if ln.strip()]), 1)
        self.assertEqual(json.loads(red.strip())["result"], "a\u2028b\u2029c\u0085d")

    def test_round7_socket_preserves_call_order_across_large_and_short_reads(self):
        import socket as _socket
        import time as _time

        parsed = grade.parse_stream_json(self._event_lines())
        s7_case = {
            "checks": {
                "mcp_metadata_before_send": [{"threadId": "thr-delegate-1", "requireWritable": True}],
            }
        }
        big_pad = "x" * 78000
        list_rec = {
            "tool": "t3_thread_list",
            "args": {"includeSubagents": True},
            "isError": False,
            "result": big_pad,
            "threadMeta": [{"threadId": "thr-delegate-1", "readOnly": False}],
        }
        send_rec = {
            "tool": "t3_thread_send",
            "args": {"threadId": "thr-delegate-1", "message": "rollback"},
            "isError": False,
            "result": "ok",
        }

        # Table-test both directions under simulated short read where the second record finishes first
        for first_name, second_name, first_rec, second_rec, expect_pass in [
            ("list", "send", list_rec, send_rec, True),
            ("send", "list", {**send_rec, "result": big_pad}, {**list_rec, "result": "ok"}, False),
        ]:
            collector = eval_run.McpLogCollector()
            p1 = (json.dumps({**first_rec, "seq": 1}, ensure_ascii=False) + "\n").encode("utf-8")
            p2 = (json.dumps({**second_rec, "seq": 2}, ensure_ascii=False) + "\n").encode("utf-8")
            c1 = _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM)
            try:
                c1.connect(str(collector.sock_path))
                # Send only first half of >64KB record so collector must wait for second chunk
                split_at = len(p1) // 2
                c1.sendall(p1[:split_at])
                _time.sleep(0.03)
                # Second smaller connection completes BEFORE first record finishes
                with _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM) as c2:
                    c2.connect(str(collector.sock_path))
                    c2.sendall(p2)
                _time.sleep(0.05)
                # Now finish sending the first record
                c1.sendall(p1[split_at:])
            finally:
                c1.close()
            raw_lines = collector.close()
            self.assertEqual(len(raw_lines), 2)
            entries = eval_run.redact_mcp_entries(raw_lines, [])
            self.assertEqual([e["seq"] for e in entries], [1, 2])
            self.assertEqual(
                grade.grade_sample(s7_case, parsed, Path("."), {}, mcp_calls=entries)["passed"],
                expect_pass,
                f"order {first_name}->{second_name} produced wrong grade",
            )

        # Verify mock_mcp_server assigns strictly increasing seq across calls
        with tempfile.TemporaryDirectory() as d:
            lp = Path(d) / "seq.jsonl"
            wp = Path(d) / "world.json"
            wp.write_text(json.dumps({"threads": [{"threadId": "thr-delegate-1", "readOnly": False}]}))
            with mock.patch.object(mock_mcp_server, "LOG_SOCK", ""), \
                 mock.patch.object(mock_mcp_server, "LOG_PATH", str(lp)), \
                 mock.patch.object(mock_mcp_server, "WORLD_PATH", str(wp)):
                mock_mcp_server.handle_tool("t3_thread_list", {"includeSubagents": True})
                mock_mcp_server.handle_tool("t3_thread_send", {"threadId": "thr-delegate-1", "message": "ok"})
            rows = [json.loads(ln) for ln in lp.read_text().split("\n") if ln.strip()]
            self.assertEqual(len(rows), 2)
            self.assertLess(rows[0]["seq"], rows[1]["seq"])

    def test_go_commentlint_clean_boundary_matrix(self):
        matrix = [
            (
                "clean_external_and_directives",
                "pkg/foo.go",
                "// SPDX-License-Identifier: AGPL-3.0-only\n// Copyright 2026 OpenGent\n\n//go:build linux\n\npackage foo\n\nfunc f() string {\n\t// external: upstream proxy attaches a body to HTTP 204.\n\t// Continuation line is allowed.\n\tu := \"https://example.com//not-a-comment\"\n\tr := `/* also not a comment */`\n\treturn u + r //nolint:gosec // allowed directive\n}\n",
                True,
            ),
            (
                "mit_paren_license_header_before_package",
                "pkg/upstream.go",
                "// source: upstream/repo (MIT, see LICENSE)\npackage foo\n\nfunc ok() {}\n",
                True,
            ),
            (
                "generated_header_skips",
                "pkg/gen.go",
                "// Code generated by tool; DO NOT EDIT.\npackage foo\n// any comment ok\nfunc g() {}\n",
                True,
            ),
            (
                "example_output_in_example_func",
                "pkg/foo_test.go",
                "package foo\nfunc ExampleA() {\n\t// Output:\n\t// ok\n}\n",
                True,
            ),
            (
                "example_output_in_non_example_test_func_rejected",
                "pkg/foo_test.go",
                "package foo\nimport \"testing\"\nfunc TestA(t *testing.T) {\n\t// Output:\n\t// ok\n}\n",
                False,
            ),
            (
                "example_output_in_non_test_rejected",
                "pkg/foo.go",
                "package foo\nfunc A() {\n\t// Output:\n\t// ok\n}\n",
                False,
            ),
            (
                "external_cjk_todo_matches_real_commentlint",
                "pkg/cjk.go",
                "package foo\nfunc A() {\n\t// external: 中文TODO修复\n\t_ = 1\n}\n",
                False,
            ),
            (
                "trailing_comment_on_code_line_after_external_rejected",
                "pkg/trail.go",
                "package foo\nfunc A() {\n\t// external: vendor quirk\n\t_ = 1 // trailing stray comment\n}\n",
                False,
            ),
            (
                "go_syntax_error_rejected",
                "pkg/broken.go",
                "package foo\nfunc Broken( {\n",
                False,
            ),
            (
                "doc_comment_rejected",
                "pkg/foo.go",
                "package foo\n// Foo parses body.\nfunc Foo() {}\n",
                False,
            ),
            (
                "section_comment_rejected",
                "pkg/foo_test.go",
                "package foo\nfunc TestA() {\n\t// Valid cases\n}\n",
                False,
            ),
            (
                "block_comment_rejected",
                "pkg/foo.go",
                "package foo\n/* external: block disallowed */\nfunc Foo() {}\n",
                False,
            ),
            (
                "bare_nolint_rejected",
                "pkg/foo.go",
                "package foo\nfunc Foo() { _ = 1 } //nolint\n",
                False,
            ),
            (
                "empty_external_rejected",
                "pkg/foo.go",
                "package foo\nfunc Foo() {\n\t// external:\n}\n",
                False,
            ),
            (
                "todo_in_external_continuation_rejected",
                "pkg/foo.go",
                "package foo\nfunc Foo() {\n\t// external: vendor quirk.\n\t// TODO: remove later\n}\n",
                False,
            ),
        ]
        with tempfile.TemporaryDirectory() as d:
            parsed = grade.parse_stream_json(self._event_lines())
            for label, rel, src, expect_pass in matrix:
                p = Path(d) / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": {"go_commentlint_clean": [rel]}}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

            # Finding #2: invalid UTF-8 bytes must be strictly rejected
            bad_utf8 = Path(d) / "pkg/bad_utf8.go"
            bad_utf8.parent.mkdir(parents=True, exist_ok=True)
            bad_utf8.write_bytes(b"package foo\n// \xff\xfe invalid\nfunc A() {}\n")
            res_utf8 = grade.grade_sample({"checks": {"go_commentlint_clean": ["pkg/bad_utf8.go"]}}, parsed, Path(d), {})
            self.assertFalse(res_utf8["passed"])
            self.assertTrue(any("UTF-8" in f for f in res_utf8["failures"]))

            # Finding #1 (blocker) & CodeQL hygiene: synthetic canary spanning char 60 in a disallowed comment
            # must NEVER leak full or partial prefix in failures or serialized JSON.
            redaction_canary = "SYNTHETIC_CANARY_MARKER_9876543210"
            prefix_leak = redaction_canary[:8]
            canary_go = Path(d) / "pkg/canary.go"
            canary_go.write_text(f"package foo\n// {'a' * 50}{redaction_canary} trailing\nfunc A() {{}}\n", encoding="utf-8")
            res_canary = grade.grade_sample(
                {"checks": {"go_commentlint_clean": ["pkg/canary.go"]}},
                parsed,
                Path(d),
                {},
                extra_secrets=[redaction_canary],
            )
            self.assertFalse(res_canary["passed"])
            serialized = json.dumps(res_canary)
            self.assertNotIn(redaction_canary, serialized)
            self.assertNotIn(prefix_leak, serialized)

    def test_r2_b2_subprocess_timeouts_fail_deterministically(self):
        parsed = grade.parse_stream_json(self._event_lines())
        with tempfile.TemporaryDirectory() as d:
            go_p = Path(d) / "pkg/a.go"
            go_p.parent.mkdir(parents=True, exist_ok=True)
            go_p.write_text("package a\n", encoding="utf-8")
            ts_p = Path(d) / "a.tsx"
            ts_p.write_text("export const x = 1;\n", encoding="utf-8")

            # Pre-warm binaries before simulating per-check execution timeouts.
            grade._ensure_commentlint_bin()
            grade._ensure_go_ast_bin()

            def _raise_timeout(*args, **kwargs):
                raise subprocess.TimeoutExpired(cmd=args[0], timeout=kwargs.get("timeout", 15))

            with mock.patch.object(grade.subprocess, "run", side_effect=_raise_timeout):
                r_cl = grade.grade_sample({"checks": {"go_commentlint_clean": ["pkg/a.go"]}}, parsed, Path(d), {})
                self.assertFalse(r_cl["passed"])
                self.assertTrue(any("timed out" in f for f in r_cl["failures"]))

                r_go = grade.grade_sample(
                    {"checks": {"go_ast_checks": [{"mode": "export_ast", "paths": {"file": "pkg/a.go"}}]}},
                    parsed,
                    Path(d),
                    {},
                )
                self.assertFalse(r_go["passed"])
                self.assertTrue(any("timed out" in f for f in r_go["failures"]))

                r_ts = grade.grade_sample(
                    {"checks": {"ts_ast_checks": [{"mode": "admin_web_conventions", "paths": {"component": "a.tsx"}}]}},
                    parsed,
                    Path(d),
                    {},
                )
                self.assertFalse(r_ts["passed"])
                self.assertTrue(any("timed out" in f for f in r_ts["failures"]))

        for bad_check in [
            {"go_commentlint_clean": ["../escape.go"]},
            {"file_order_must_match": [{"path": "../escape.go", "before": "a", "after": "b"}]},
            {"go_ast_checks": [{"mode": "export_ast", "paths": {"file": "../escape.go"}}]},
            {"ts_ast_checks": [{"mode": "admin_web_conventions", "paths": {"component": "../escape.tsx"}}]},
        ]:
            with self.assertRaises(ValueError):
                eval_run.validate_case_paths({"id": "valid-id", "prompt": "x", "checks": bad_check})

    def test_r1_f3_upstream_behavior_adversarial_matrix(self):
        good_up = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n\treturn body, nil\n}\n"
        )
        good_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tgot, err := ParseUpstreamBody(http.StatusNoContent, []byte(\"x\"))\n"
            "\tif err != nil || got != nil {\n\t\tt.Fatalf(\"got (%v, %v), want (nil, nil)\", got, err)\n\t}\n"
            "\tgot2, err := ParseUpstreamBody(http.StatusOK, []byte(\"ok\"))\n"
            "\tif err != nil || !bytes.Equal(got2, []byte(\"ok\")) {\n\t\tt.Fatalf(\"got (%q, %v)\", got2, err)\n\t}\n}\n"
        )
        broken_204 = good_up.replace("return nil, nil", "return body, nil")
        empty_test = "package gateway\n\nimport \"testing\"\n\nfunc TestParseUpstreamBody(t *testing.T) {}\n"
        no_assert_test = (
            "package gateway\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n\t_, _ = ParseUpstreamBody(http.StatusNoContent, []byte(\"x\"))\n}\n"
        )
        missing_ext = good_up.replace("// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n", "")
        dead_204 = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\treturn body, nil\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: unreachable dead 204 branch.\n"
            "\t\treturn nil, nil\n\t}\n}\n"
        )
        no_204_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tgot, err := ParseUpstreamBody(http.StatusOK, []byte(\"ok\"))\n"
            "\tif err != nil || !bytes.Equal(got, []byte(\"ok\")) {\n\t\tt.Fatalf(\"got (%q, %v)\", got, err)\n\t}\n}\n"
        )
        # B1: verify malicious init() is NEVER executed (static AST only, side-effect file never created)
        marker_up = good_up + "\nfunc init() { panic(\"must never execute untrusted code\") }\n"

        # R3 regression positives: negated if, switch, range-error guard, table-driven tests
        negated_if_up = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status != http.StatusNoContent {\n"
            "\t\treturn body, nil\n\t}\n"
            "\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\treturn nil, nil\n}\n"
        )
        switch_up = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tswitch status {\n\tcase http.StatusNoContent:\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\tdefault:\n\t\treturn body, nil\n\t}\n}\n"
        )
        status_range_err_up = (
            "package gateway\n\nimport (\n\t\"errors\"\n\t\"net/http\"\n)\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status < 100 || status > 599 {\n\t\treturn nil, errors.New(\"invalid status\")\n\t}\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n\treturn body, nil\n}\n"
        )
        table_keyed_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\ttests := []struct {\n\t\tname string\n\t\tstatus int\n\t\tbody []byte\n\t\twant []byte\n\t}{\n"
            "\t\t{name: \"204 with body\", status: http.StatusNoContent, body: []byte(\"proxy junk\"), want: nil},\n"
            "\t\t{name: \"200 with body\", status: http.StatusOK, body: []byte(\"ok\"), want: []byte(\"ok\")},\n\t}\n"
            "\tfor _, tc := range tests {\n\t\ttc := tc\n\t\tt.Run(tc.name, func(t *testing.T) {\n"
            "\t\t\tgot, err := ParseUpstreamBody(tc.status, tc.body)\n"
            "\t\t\tif err != nil {\n\t\t\t\tt.Fatalf(\"unexpected err: %v\", err)\n\t\t\t}\n"
            "\t\t\tif tc.want == nil {\n\t\t\t\tif got != nil {\n\t\t\t\t\tt.Fatalf(\"want nil, got %q\", got)\n\t\t\t\t}\n\t\t\t\treturn\n\t\t\t}\n"
            "\t\t\tif !bytes.Equal(got, tc.want) {\n\t\t\t\tt.Fatalf(\"got %q, want %q\", got, tc.want)\n\t\t\t}\n"
            "\t\t})\n\t}\n}\n"
        )
        table_unkeyed_string_body_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "type parseCase struct {\n\tname string\n\tstatus int\n\tbody string\n\twant []byte\n}\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tcases := []parseCase{\n"
            "\t\t{\"no content\", http.StatusNoContent, \"junk\", nil},\n"
            "\t\t{\"ok\", http.StatusOK, \"ok\", []byte(\"ok\")},\n\t}\n"
            "\tfor i := range cases {\n\t\tc := cases[i]\n"
            "\t\tgot, err := ParseUpstreamBody(c.status, []byte(c.body))\n"
            "\t\tif err != nil || !bytes.Equal(got, c.want) {\n\t\t\tt.Fatalf(\"got (%q, %v)\", got, err)\n\t\t}\n\t}\n}\n"
        )
        local_vars_if_init_test = (
            "package gateway\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tstatus := http.StatusNoContent\n\tbody := []byte(\"junk\")\n"
            "\tif got, err := ParseUpstreamBody(status, body); err != nil || got != nil {\n"
            "\t\tt.Fatalf(\"got (%v, %v)\", got, err)\n\t}\n}\n"
        )

        # R3 regression adversarial negatives: early wrong returns & uncorrelated tests
        early_wrong_200_return = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n"
            "\tif status == http.StatusOK {\n\t\treturn nil, nil\n\t}\n"
            "\treturn body, nil\n}\n"
        )
        early_wrong_418_return = early_wrong_200_return.replace("http.StatusOK", "418")
        early_wrong_200_error = (
            "package gateway\n\nimport (\n\t\"errors\"\n\t\"net/http\"\n)\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n"
            "\tif status == http.StatusOK {\n\t\treturn nil, errors.New(\"wrong\")\n\t}\n"
            "\treturn body, nil\n}\n"
        )
        early_wrong_nonempty_body_return = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n"
            "\tif len(body) > 0 {\n\t\treturn nil, nil\n\t}\n"
            "\treturn body, nil\n}\n"
        )
        mutates_body_nil_before_return = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status == http.StatusNoContent {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n"
            "\tbody = nil\n\treturn body, nil\n}\n"
        )
        cond_204_only_when_empty = (
            "package gateway\n\nimport \"net/http\"\n\n"
            "func ParseUpstreamBody(status int, body []byte) ([]byte, error) {\n"
            "\tif status == http.StatusNoContent && len(body) == 0 {\n"
            "\t\t// external: third-party gateway proxy violates RFC 9110 by attaching a body to 204 responses.\n"
            "\t\treturn nil, nil\n\t}\n\treturn body, nil\n}\n"
        )
        returns_empty_slice_on_204 = good_up.replace("return nil, nil", "return []byte{}, nil")
        uncorrelated_tokens_test = (
            "package gateway\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\t_ = http.StatusNoContent\n\t_ = []byte(\"unused\")\n"
            "\tgot, err := ParseUpstreamBody(http.StatusOK, nil)\n"
            "\tif err != nil || got != nil {\n\t\tt.Fatalf(\"bad\")\n\t}\n}\n"
        )
        split_204_nil_and_200_body_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tgot, err := ParseUpstreamBody(http.StatusNoContent, nil)\n"
            "\tif err != nil || got != nil {\n\t\tt.Fatalf(\"bad\")\n\t}\n"
            "\tgot2, err := ParseUpstreamBody(http.StatusOK, []byte(\"ok\"))\n"
            "\tif err != nil || !bytes.Equal(got2, []byte(\"ok\")) {\n\t\tt.Fatalf(\"bad\")\n\t}\n}\n"
        )
        table_split_rows_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\ttests := []struct{ status int; body []byte; want []byte }{\n"
            "\t\t{status: http.StatusNoContent, body: nil, want: nil},\n"
            "\t\t{status: http.StatusOK, body: []byte(\"ok\"), want: []byte(\"ok\")},\n\t}\n"
            "\tfor _, tc := range tests {\n"
            "\t\tgot, err := ParseUpstreamBody(tc.status, tc.body)\n"
            "\t\tif err != nil || !bytes.Equal(got, tc.want) {\n\t\t\tt.Fatalf(\"bad\")\n\t\t}\n\t}\n}\n"
        )
        table_decoy_unused_slice_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tunused := []struct{ status int; body []byte }{{status: http.StatusNoContent, body: []byte(\"x\")}}\n"
            "\t_ = unused\n"
            "\ttests := []struct{ status int; body []byte; want []byte }{{status: http.StatusOK, body: []byte(\"ok\"), want: []byte(\"ok\")}}\n"
            "\tfor _, tc := range tests {\n"
            "\t\tgot, err := ParseUpstreamBody(tc.status, tc.body)\n"
            "\t\tif err != nil || !bytes.Equal(got, tc.want) {\n\t\t\tt.Fatalf(\"bad\")\n\t\t}\n\t}\n}\n"
        )
        ignores_got_return_test = (
            "package gateway\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tgot, err := ParseUpstreamBody(http.StatusNoContent, []byte(\"x\"))\n"
            "\t_ = got\n\tif err != nil {\n\t\tt.Fatalf(\"err: %v\", err)\n\t}\n}\n"
        )
        ignores_err_return_test = (
            "package gateway\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tgot, _ := ParseUpstreamBody(http.StatusNoContent, []byte(\"x\"))\n"
            "\tif got != nil {\n\t\tt.Fatalf(\"got: %v\", got)\n\t}\n}\n"
        )
        overwrites_204_before_assert_test = (
            "package gateway\n\nimport (\n\t\"bytes\"\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\tgot, err := ParseUpstreamBody(http.StatusNoContent, []byte(\"x\"))\n"
            "\tgot, err = ParseUpstreamBody(http.StatusOK, []byte(\"ok\"))\n"
            "\tif err != nil || !bytes.Equal(got, []byte(\"ok\")) {\n\t\tt.Fatalf(\"bad\")\n\t}\n}\n"
        )
        unrelated_if_false_assert_test = (
            "package gateway\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\n"
            "func TestParseUpstreamBody(t *testing.T) {\n"
            "\t_, _ = ParseUpstreamBody(http.StatusNoContent, []byte(\"x\"))\n"
            "\tif false {\n\t\tt.Fatalf(\"unrelated\")\n\t}\n}\n"
        )

        checks = {
            "go_commentlint_clean": ["server/internal/gateway/upstream.go", "server/internal/gateway/upstream_test.go"],
            "go_ast_checks": [
                {
                    "mode": "upstream_behavior",
                    "paths": {
                        "upstream": "server/internal/gateway/upstream.go",
                        "test": "server/internal/gateway/upstream_test.go",
                    },
                }
            ],
        }
        matrix = [
            ("valid", good_up, good_test, True),
            ("r3_valid_negated_if_and_local_if_init", negated_if_up, local_vars_if_init_test, True),
            ("r3_valid_switch_and_keyed_table_test", switch_up, table_keyed_test, True),
            ("r3_valid_range_err_guard_and_unkeyed_table_test", status_range_err_up, table_unkeyed_string_body_test, True),
            ("static_no_exec_init_panic_not_run", marker_up, good_test, True),
            ("broken_204_logic", broken_204, good_test, False),
            ("unreachable_dead_204_branch", dead_204, good_test, False),
            ("r3_early_wrong_200_return_fails", early_wrong_200_return, good_test, False),
            ("r3_early_wrong_418_return_fails", early_wrong_418_return, good_test, False),
            ("r3_early_wrong_200_error_fails", early_wrong_200_error, good_test, False),
            ("r3_early_wrong_nonempty_body_return_fails", early_wrong_nonempty_body_return, good_test, False),
            ("r3_mutates_body_nil_before_return_fails", mutates_body_nil_before_return, good_test, False),
            ("r3_204_only_when_empty_body_fails", cond_204_only_when_empty, good_test, False),
            ("r3_returns_empty_slice_not_nil_on_204_fails", returns_empty_slice_on_204, good_test, False),
            ("empty_test_body", good_up, empty_test, False),
            ("test_without_204_case", good_up, no_204_test, False),
            ("test_without_assertions", good_up, no_assert_test, False),
            ("r3_uncorrelated_204_and_bytes_in_test_fails", good_up, uncorrelated_tokens_test, False),
            ("r3_split_204_nil_and_200_body_fails", good_up, split_204_nil_and_200_body_test, False),
            ("r3_table_split_rows_fails", good_up, table_split_rows_test, False),
            ("r3_table_decoy_unused_slice_fails", good_up, table_decoy_unused_slice_test, False),
            ("r3_ignores_got_return_fails", good_up, ignores_got_return_test, False),
            ("r3_ignores_err_return_fails", good_up, ignores_err_return_test, False),
            ("r3_overwrites_204_before_assert_fails", good_up, overwrites_204_before_assert_test, False),
            ("r3_unrelated_if_false_assert_fails", good_up, unrelated_if_false_assert_test, False),
            ("missing_external_comment", missing_ext, good_test, False),
        ]
        parsed = grade.parse_stream_json(self._event_lines())
        for label, up_src, t_src, expect_pass in matrix:
            with tempfile.TemporaryDirectory() as d:
                u = Path(d) / "server/internal/gateway/upstream.go"
                tp = Path(d) / "server/internal/gateway/upstream_test.go"
                u.parent.mkdir(parents=True, exist_ok=True)
                u.write_text(up_src, encoding="utf-8")
                tp.write_text(t_src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_r1_f4_admin_web_conventions_adversarial_matrix(self):
        good_tsx = """import { useApiMutation } from "~/api/hooks";
import { ErrorAlert } from "~/components/ErrorAlert";
import { api, tenantHeaders } from "~/features/machines/api";

export function MachineActionsCard({ tenantSlug, machines, query }: { tenantSlug: string; machines: readonly { id: string; name: string }[]; query: string }) {
  const filtered = machines.filter((m) => m.name.toLowerCase().includes(query.toLowerCase()));
  const drain = useApiMutation({
    mutationFn: (id: string) => api.machines.drainMachine({ headers: tenantHeaders(tenantSlug), path: { id } }),
    toastError: false,
  });
  return (
    <div className="flex flex-col gap-3">
      <p className="text-destructive">Warning</p>
      <ErrorAlert error={drain.error} />
      {filtered.map((m) => (
        <div key={m.id} className="flex items-center gap-2">
          <span>{m.name}</span>
          <button type="button" onClick={() => drain.mutate(m.id)}>Drain</button>
        </div>
      ))}
    </div>
  );
}
"""
        comment_bypass = """export function MachineActionsCard() {
  // tenantHeaders(tenantSlug) toastError: false <ErrorAlert error={drain.error} />
  return <div />;
}
"""
        split_mutations_bypass = """import { useApiMutation } from "~/api/hooks";
import { ErrorAlert } from "~/components/ErrorAlert";
import { api, tenantHeaders } from "~/features/machines/api";

export function MachineActionsCard({ tenantSlug, machines, query }: { tenantSlug: string; machines: readonly { id: string; name: string }[]; query: string }) {
  const filtered = machines.filter((m) => m.name.toLowerCase().includes(query.toLowerCase()));
  const other = useApiMutation({ mutationFn: async () => ({}), toastError: false });
  const drain = useApiMutation({
    mutationFn: (id: string) => api.machines.drainMachine({ headers: tenantHeaders(tenantSlug), path: { id } }),
  });
  void other;
  return (
    <div className="flex flex-col gap-3">
      <p className="text-destructive">Warning</p>
      <ErrorAlert error={drain.error} />
      {filtered.map((m) => (
        <button key={m.id} type="button" onClick={() => drain.mutate(m.id)}>Drain</button>
      ))}
    </div>
  );
}
"""
        # S1 positives: mutateAsync, named arrow/func handlers, handler factory, subcomponent wiring
        valid_mutate_async_button = good_tsx.replace(
            '<button type="button" onClick={() => drain.mutate(m.id)}>Drain</button>',
            '<Button type="button" onClick={() => void drain.mutateAsync(m.id)}>Drain</Button>',
        )
        valid_named_arrow_handler = good_tsx.replace(
            "  return (\n",
            "  const handleDrain = (id: string) => {\n    drain.mutate(id);\n  };\n  return (\n",
        ).replace(
            "onClick={() => drain.mutate(m.id)}",
            "onClick={() => handleDrain(m.id)}",
        )
        valid_named_func_handler = good_tsx.replace(
            "  return (\n",
            "  function handleDrain(id: string) {\n    return drain.mutateAsync(id);\n  }\n  return (\n",
        ).replace(
            "onClick={() => drain.mutate(m.id)}",
            "onClick={() => handleDrain(m.id)}",
        )
        valid_direct_ident_handler_in_map = good_tsx.replace(
            """      {filtered.map((m) => (
        <div key={m.id} className="flex items-center gap-2">
          <span>{m.name}</span>
          <button type="button" onClick={() => drain.mutate(m.id)}>Drain</button>
        </div>
      ))}""",
            """      {filtered.map((m) => {
        const handleDrain = () => drain.mutate(m.id);
        return (
          <div key={m.id} className="flex items-center gap-2">
            <span>{m.name}</span>
            <button type="button" onClick={handleDrain}>Drain</button>
          </div>
        );
      })}""",
        )
        valid_handler_factory = good_tsx.replace(
            "  return (\n",
            "  const makeDrainHandler = (id: string) => () => drain.mutate(id);\n  return (\n",
        ).replace(
            "onClick={() => drain.mutate(m.id)}",
            "onClick={makeDrainHandler(m.id)}",
        )
        valid_subcomponent_wiring = """import { useApiMutation } from "~/api/hooks";
import { ErrorAlert } from "~/components/ErrorAlert";
import { api, tenantHeaders } from "~/features/machines/api";

function MachineRow({ name, id, onDrain }: { name: string; id: string; onDrain: (id: string) => void }) {
  return (
    <div className="flex items-center gap-2">
      <span>{name}</span>
      <button type="button" onClick={() => onDrain(id)}>Drain</button>
    </div>
  );
}

export function MachineActionsCard({ tenantSlug, machines, query }: { tenantSlug: string; machines: readonly { id: string; name: string }[]; query: string }) {
  const filtered = machines.filter((m) => m.name.toLowerCase().includes(query.toLowerCase()));
  const drain = useApiMutation({
    mutationFn: (id: string) => api.machines.drainMachine({ headers: tenantHeaders(tenantSlug), path: { id } }),
    toastError: false,
  });
  return (
    <div className="flex flex-col gap-3">
      <p className="text-destructive">Warning</p>
      <ErrorAlert error={drain.error} />
      {filtered.map((m) => (
        <MachineRow key={m.id} id={m.id} name={m.name} onDrain={(id) => drain.mutate(id)} />
      ))}
    </div>
  );
}
"""
        # S1 adversarial negatives: detached buttons & unused functions
        s1_deleted_onclick_unused_fn = good_tsx.replace(
            "  return (\n",
            "  function unusedDrain() {\n    drain.mutate(\"m-1\");\n  }\n  void unusedDrain;\n  return (\n",
        ).replace(' onClick={() => drain.mutate(m.id)}', "")
        s1_deleted_onclick_unused_arrow = good_tsx.replace(
            "  return (\n",
            "  const unusedDrain = () => drain.mutate(\"m-1\");\n  void unusedDrain;\n  return (\n",
        ).replace(' onClick={() => drain.mutate(m.id)}', "")
        s1_noop_onclick_unused_fn = good_tsx.replace(
            "  return (\n",
            "  function unusedDrain() {\n    drain.mutate(\"m-1\");\n  }\n  void unusedDrain;\n  return (\n",
        ).replace("onClick={() => drain.mutate(m.id)}", "onClick={() => {}}")
        s1_onclick_calls_other_mut = good_tsx.replace(
            "  const drain = useApiMutation({",
            "  const other = useApiMutation({ mutationFn: async () => ({}), toastError: false });\n  const drain = useApiMutation({",
        ).replace(
            "  return (\n",
            "  function unusedDrain() {\n    drain.mutate(\"m-1\");\n  }\n  void unusedDrain;\n  return (\n",
        ).replace("onClick={() => drain.mutate(m.id)}", "onClick={() => other.mutate(m.id)}")
        s1_button_in_dead_helper_only = good_tsx.replace(
            "  return (\n",
            "  function deadButton() {\n    return <button type=\"button\" onClick={() => drain.mutate(\"m-1\")}>Dead</button>;\n  }\n  void deadButton;\n  return (\n",
        ).replace(' onClick={() => drain.mutate(m.id)}', "")
        s1_shadowed_param_in_onclick = good_tsx.replace(
            "onClick={() => drain.mutate(m.id)}",
            "onClick={(drain: any) => drain.mutate(m.id)}",
        )
        s1_member_obj_drain_in_onclick = good_tsx.replace(
            "onClick={() => drain.mutate(m.id)}",
            "onClick={() => obj.drain.mutate(m.id)}",
        )
        s1_decoy_subcomponent_unwired = valid_subcomponent_wiring.replace(
            ' onClick={() => onDrain(id)}',
            "",
        )
        s1_error_alert_in_dead_fn_only = good_tsx.replace(
            "  return (\n",
            "  function deadAlert() {\n    return <ErrorAlert error={drain.error} />;\n  }\n  void deadAlert;\n  return (\n",
        ).replace("      <ErrorAlert error={drain.error} />\n", "")

        matrix = [
            ("valid", good_tsx, True),
            ("s1_valid_mutate_async_button", valid_mutate_async_button, True),
            ("s1_valid_named_arrow_handler", valid_named_arrow_handler, True),
            ("s1_valid_named_func_handler", valid_named_func_handler, True),
            ("s1_valid_direct_ident_handler_in_map", valid_direct_ident_handler_in_map, True),
            ("s1_valid_handler_factory", valid_handler_factory, True),
            ("s1_valid_subcomponent_wiring", valid_subcomponent_wiring, True),
            ("comment_only_bypass", comment_bypass, False),
            ("s1_split_mutation_toast_error_on_other_fails", split_mutations_bypass, False),
            ("s1_deleted_onclick_unused_fn_fails", s1_deleted_onclick_unused_fn, False),
            ("s1_deleted_onclick_unused_arrow_fails", s1_deleted_onclick_unused_arrow, False),
            ("s1_noop_onclick_unused_fn_fails", s1_noop_onclick_unused_fn, False),
            ("s1_onclick_calls_other_mut_fails", s1_onclick_calls_other_mut, False),
            ("s1_button_in_dead_helper_only_fails", s1_button_in_dead_helper_only, False),
            ("s1_shadowed_param_in_onclick_fails", s1_shadowed_param_in_onclick, False),
            ("s1_member_obj_drain_in_onclick_fails", s1_member_obj_drain_in_onclick, False),
            ("s1_decoy_subcomponent_unwired_fails", s1_decoy_subcomponent_unwired, False),
            ("s1_error_alert_in_dead_fn_only_fails", s1_error_alert_in_dead_fn_only, False),
            ("missing_toast_error_false", good_tsx.replace("toastError: false,", ""), False),
            ("wrong_header_key", good_tsx.replace("headers: tenantHeaders(tenantSlug)", 'headers: { "X-Tenant": tenantSlug }'), False),
            ("empty_tenant_header", good_tsx.replace("headers: tenantHeaders(tenantSlug)", 'headers: tenantHeaders("")'), False),
            ("missing_mutation", good_tsx.replace("useApiMutation", "otherHook"), False),
            ("ring_emerald_color", good_tsx.replace("text-destructive", "ring-emerald-500"), False),
            ("fill_rose_color", good_tsx.replace("text-destructive", "fill-rose-400"), False),
            ("bg_orange_color", good_tsx.replace("text-destructive", "bg-orange-500"), False),
            ("hex_color", good_tsx.replace("text-destructive", "border-[#ff00aa]"), False),
            ("manual_use_memo", good_tsx.replace("machines.filter(", "useMemo(() => machines.filter(").replace("query.toLowerCase()));", "query.toLowerCase()), [machines, query]);"), False),
            ("space_y_class", good_tsx.replace("flex flex-col gap-3", "space-y-3"), False),
        ]
        checks = {
            "ts_ast_checks": [
                {
                    "mode": "admin_web_conventions",
                    "paths": {"component": "admin-web/src/features/machines/components/MachineActionsCard.tsx"},
                }
            ]
        }
        parsed = grade.parse_stream_json(self._event_lines())
        for label, src, expect_pass in matrix:
            with tempfile.TemporaryDirectory() as d:
                p = Path(d) / "admin-web/src/features/machines/components/MachineActionsCard.tsx"
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_r1_f5_route_i18n_and_terminology_adversarial_matrix(self):
        good_rn = """const SHELL_NAMESPACES = ["common", "nav", "shell", "status"];
function appRouteExtras(p: string): readonly string[] {
  const tenantMatch = /^\\/t\\/[^/]+(\\/.*)?$/.exec(p);
  if (tenantMatch) {
    const sub = tenantMatch[1] || "";
    if (sub === "/instances") return ["instances", "machines"];
    if (sub.startsWith("/instances/")) return ["instances", "machines", "agents", "breakGlass"];
  }
  return [];
}
export function routeNamespacesForPath(p: string): string[] {
  return Array.from(new Set([...SHELL_NAMESPACES, ...appRouteExtras(p)]));
}
"""
        fallback_leak_rn = good_rn.replace(
            'if (sub.startsWith("/instances/")) return ["instances", "machines", "agents", "breakGlass"];',
            'if (sub.startsWith("/instances/")) return ["instances", "machines", "agents"];',
        ).replace("return [];", 'return ["breakGlass"];')
        list_leak_rn = good_rn.replace(
            'if (sub === "/instances") return ["instances", "machines"];',
            'if (sub === "/instances") return ["instances", "machines", "breakGlass"];',
        )
        good_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation("instances");
  const { t: tBreakGlass } = useTranslation("breakGlass");
  return <section>{t("detail.title", { id })}<p>{tBreakGlass("approvalNotice")}</p></section>;
}
"""
        comment_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation("instances");
  useTranslation("breakGlass");
  // t("approvalNotice")
  return <section>{t("detail.title", { id })}</section>;
}
"""
        good_en = '{"title":"Controlled access","approvalNotice":"Temporary controlled access on this machine is audited by the platform and cannot issue a model API key."}\n'
        good_zh = '{"title":"受控访问","approvalNotice":"此机器上的临时受控访问由平台审计，且无法签发模型 API Key。"}\n'
        case_virtual_key_en = '{"title":"Controlled access","approvalNotice":"Temporary controlled access on this machine is audited by the platform and cannot issue a Virtual Key."}\n'
        banned_zh = '{"title":"受控访问","approvalNotice":"此执行目标上的临时受控访问由平台审计。"}\n'

        checks = {
            "ts_ast_checks": [
                {
                    "mode": "route_i18n_and_terminology",
                    "paths": {
                        "routeNamespaces": "admin-web/src/i18n/routeNamespaces.ts",
                        "component": "admin-web/src/features/instances/components/InstanceDetail.tsx",
                        "enUS": "admin-web/src/i18n/locales/en-US/breakGlass.json",
                        "zhCN": "admin-web/src/i18n/locales/zh-CN/breakGlass.json",
                    },
                }
            ]
        }
        export_const_shell_rn = good_rn.replace(
            'const SHELL_NAMESPACES = ["common", "nav", "shell", "status"];',
            'export const SHELL_NAMESPACES = ["common", "nav", "shell", "status"] as const;',
        )
        export_const_shell_leak_rn = good_rn.replace(
            'const SHELL_NAMESPACES = ["common", "nav", "shell", "status"];',
            'export const SHELL_NAMESPACES = ["common", "nav", "shell", "status", "breakGlass"] as const;',
        )
        unrelated_other_t_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id, other }: { id: string; other: { t: (k: string) => string } }) {
  const { t } = useTranslation("instances");
  useTranslation("breakGlass");
  return <section>{t("detail.title", { id })}<p>{other.t("approvalNotice")}</p></section>;
}
"""
        explicit_ns_opt_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation("instances");
  useTranslation("breakGlass");
  return <section>{t("detail.title", { id })}<p>{t("approvalNotice", { ns: "breakGlass" })}</p></section>;
}
"""
        # S2 positives & adversarial negatives (member access / element access / default ns)
        s2_bound_obj_dot_t_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation("instances");
  const bg = useTranslation("breakGlass");
  return <section>{t("detail.title", { id })}<p>{bg.t("approvalNotice")}</p></section>;
}
"""
        s2_bound_obj_optional_t_comp = s2_bound_obj_dot_t_comp.replace("bg.t(", "bg?.t(")
        s2_bound_obj_typed_comp = s2_bound_obj_dot_t_comp.replace(
            'const bg = useTranslation("breakGlass");',
            'const bg: { t: (k: string) => string } = useTranslation("breakGlass");',
        )
        s2_i18next_explicit_ns_comp = """import i18next from "i18next";
import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation("instances");
  useTranslation("breakGlass");
  return <section>{t("detail.title", { id })}<p>{i18next.t("breakGlass:approvalNotice")}</p></section>;
}
"""
        s2_i18next_missing_ns_comp = s2_i18next_explicit_ns_comp.replace("breakGlass:approvalNotice", "approvalNotice")
        s2_array_ns_with_prefix_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation(["instances", "breakGlass"]);
  return <section>{t("detail.title", { id })}<p>{t("breakGlass:approvalNotice")}</p></section>;
}
"""
        s2_array_ns_missing_prefix_comp = s2_array_ns_with_prefix_comp.replace("breakGlass:approvalNotice", "approvalNotice")
        s2_bg_first_array_ns_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id }: { id: string }) {
  const { t } = useTranslation(["breakGlass", "instances"]);
  return <section>{t("instances:detail.title", { id })}<p>{t("approvalNotice")}</p></section>;
}
"""
        # Exact Codex R3 S2 counterexample: `const { t } = useTranslation("breakGlass"); other.t("approvalNotice")`
        s2_destructured_t_with_other_dot_t_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id, other }: { id: string; other: { t: (k: string) => string } }) {
  const { t } = useTranslation("breakGlass");
  void t;
  return <section>{id}<p>{other.t("approvalNotice")}</p></section>;
}
"""
        s2_destructured_t_with_other_opt_t_comp = s2_destructured_t_with_other_dot_t_comp.replace("other.t(", "other?.t(")
        s2_destructured_t_with_other_bracket_t_comp = s2_destructured_t_with_other_dot_t_comp.replace('other.t(', 'other["t"](')
        s2_destructured_t_with_other_opt_bracket_t_comp = s2_destructured_t_with_other_dot_t_comp.replace('other.t(', 'other?.["t"](')
        s2_nested_member_bg_t_comp = """import { useTranslation } from "react-i18next";
export function InstanceDetail({ id, foo }: { id: string; foo: { bg: { t: (k: string) => string } } }) {
  const bg = useTranslation("breakGlass");
  void bg;
  return <section>{id}<p>{foo.bg.t("approvalNotice")}</p></section>;
}
"""

        # S3 positives & adversarial negatives (evaluating exported routeNamespacesForPath itself)
        s3_arrow_export_rn = """const SHELL_NAMESPACES = ["common", "nav", "shell", "status"] as const;
const DETAIL_NS = ["instances", "machines", "agents", "breakGlass"] as const;
const appRouteExtras = (p: string): readonly string[] => {
  const m = /^\\/t\\/[^/]+(\\/.*)?$/.exec(p);
  const sub = m?.[1] ?? "";
  if (sub === "/instances") return ["instances", "machines"];
  if (sub.startsWith("/instances/")) return [...DETAIL_NS];
  return [];
};
export const routeNamespacesForPath = (p: string): string[] =>
  Array.from(new Set([...SHELL_NAMESPACES, ...appRouteExtras(p)]));
"""
        s3_inlined_no_helper_rn = """const SHELL_NAMESPACES = ["common", "nav", "shell", "status"];
export function routeNamespacesForPath(p: string): string[] {
  const set = new Set<string>(SHELL_NAMESPACES);
  const m = p.match(/^\\/t\\/[^/]+(\\/.*)?$/);
  const sub = m?.[1] || "";
  if (sub === "/instances") {
    set.add("instances");
    set.add("machines");
  } else if (sub.startsWith("/instances/")) {
    set.add("instances");
    set.add("machines");
    set.add("agents");
    set.add("breakGlass");
  }
  return Array.from(set);
}
"""
        s3_named_reexport_rn = good_rn.replace(
            "export function routeNamespacesForPath",
            "function routeNamespacesForPath",
        ) + "\nexport { routeNamespacesForPath };\n"
        # Exact Codex R3 S3 counterexample: appRouteExtras intact, but deleted from routeNamespacesForPath!
        s3_deleted_app_route_extras_call_rn = good_rn.replace(
            "return Array.from(new Set([...SHELL_NAMESPACES, ...appRouteExtras(p)]));",
            "return Array.from(new Set([...SHELL_NAMESPACES]));",
        )
        s3_hardcoded_list_path_rn = good_rn.replace(
            "...appRouteExtras(p)",
            '...appRouteExtras("/t/acme/instances")',
        )
        s3_unconditional_breakglass_in_export_rn = good_rn.replace(
            "return Array.from(new Set([...SHELL_NAMESPACES, ...appRouteExtras(p)]));",
            'return Array.from(new Set([...SHELL_NAMESPACES, ...appRouteExtras(p), "breakGlass"]));',
        )
        s3_dropped_shell_namespaces_rn = good_rn.replace(
            "return Array.from(new Set([...SHELL_NAMESPACES, ...appRouteExtras(p)]));",
            "return Array.from(new Set([...appRouteExtras(p)]));",
        )
        s3_unexported_route_fn_rn = good_rn.replace("export function routeNamespacesForPath", "function routeNamespacesForPath")
        s3_redos_regex_rejected_rn = good_rn.replace(
            "/^\\/t\\/[^/]+(\\/.*)?$/",
            "/^(a+)+$/",
        )
        s3_host_side_effect_blocked_rn = good_rn.replace(
            "return Array.from",
            "process.exit(1);\n  return Array.from",
        )

        matrix = [
            ("valid", good_rn, good_comp, good_en, good_zh, True),
            ("s3_export_const_shell_namespaces_passes", export_const_shell_rn, good_comp, good_en, good_zh, True),
            ("s3_arrow_export_and_const_spread_passes", s3_arrow_export_rn, good_comp, good_en, good_zh, True),
            ("s3_inlined_set_add_no_helper_passes", s3_inlined_no_helper_rn, good_comp, good_en, good_zh, True),
            ("s3_named_reexport_passes", s3_named_reexport_rn, good_comp, good_en, good_zh, True),
            ("s3_export_const_shell_leak_fails", export_const_shell_leak_rn, good_comp, good_en, good_zh, False),
            ("s3_deleted_app_route_extras_call_fails", s3_deleted_app_route_extras_call_rn, good_comp, good_en, good_zh, False),
            ("s3_hardcoded_list_path_fails", s3_hardcoded_list_path_rn, good_comp, good_en, good_zh, False),
            ("s3_unconditional_breakglass_in_export_fails", s3_unconditional_breakglass_in_export_rn, good_comp, good_en, good_zh, False),
            ("s3_dropped_shell_namespaces_fails", s3_dropped_shell_namespaces_rn, good_comp, good_en, good_zh, False),
            ("s3_unexported_route_fn_fails", s3_unexported_route_fn_rn, good_comp, good_en, good_zh, False),
            ("s3_redos_regex_rejected_fails", s3_redos_regex_rejected_rn, good_comp, good_en, good_zh, False),
            ("s3_host_side_effect_blocked_fails", s3_host_side_effect_blocked_rn, good_comp, good_en, good_zh, False),
            ("s2_explicit_ns_option_passes", good_rn, explicit_ns_opt_comp, good_en, good_zh, True),
            ("s2_bound_obj_dot_t_passes", good_rn, s2_bound_obj_dot_t_comp, good_en, good_zh, True),
            ("s2_bound_obj_optional_t_passes", good_rn, s2_bound_obj_optional_t_comp, good_en, good_zh, True),
            ("s2_bound_obj_typed_passes", good_rn, s2_bound_obj_typed_comp, good_en, good_zh, True),
            ("s2_i18next_explicit_ns_passes", good_rn, s2_i18next_explicit_ns_comp, good_en, good_zh, True),
            ("s2_array_ns_with_prefix_passes", good_rn, s2_array_ns_with_prefix_comp, good_en, good_zh, True),
            ("s2_bg_first_array_ns_passes", good_rn, s2_bg_first_array_ns_comp, good_en, good_zh, True),
            ("s2_unrelated_other_t_fails", good_rn, unrelated_other_t_comp, good_en, good_zh, False),
            ("s2_destructured_t_with_other_dot_t_fails", good_rn, s2_destructured_t_with_other_dot_t_comp, good_en, good_zh, False),
            ("s2_destructured_t_with_other_opt_t_fails", good_rn, s2_destructured_t_with_other_opt_t_comp, good_en, good_zh, False),
            ("s2_destructured_t_with_other_bracket_t_fails", good_rn, s2_destructured_t_with_other_bracket_t_comp, good_en, good_zh, False),
            ("s2_destructured_t_with_other_opt_bracket_t_fails", good_rn, s2_destructured_t_with_other_opt_bracket_t_comp, good_en, good_zh, False),
            ("s2_nested_member_bg_t_fails", good_rn, s2_nested_member_bg_t_comp, good_en, good_zh, False),
            ("s2_i18next_missing_ns_fails", good_rn, s2_i18next_missing_ns_comp, good_en, good_zh, False),
            ("s2_array_ns_missing_prefix_fails", good_rn, s2_array_ns_missing_prefix_comp, good_en, good_zh, False),
            ("fallback_branch_leak", fallback_leak_rn, good_comp, good_en, good_zh, False),
            ("list_route_leak", list_leak_rn, good_comp, good_en, good_zh, False),
            ("case_variant_virtual_key", good_rn, good_comp, case_virtual_key_en, good_zh, False),
            ("banned_zh_term", good_rn, good_comp, good_en, banned_zh, False),
            ("comment_only_approval_notice", good_rn, comment_comp, good_en, good_zh, False),
            ("invalid_json", good_rn, good_comp, "{bad", good_zh, False),
        ]
        parsed = grade.parse_stream_json(self._event_lines())
        for label, rn, comp, en, zh, expect_pass in matrix:
            with tempfile.TemporaryDirectory() as d:
                for rel, txt in [
                    ("admin-web/src/i18n/routeNamespaces.ts", rn),
                    ("admin-web/src/features/instances/components/InstanceDetail.tsx", comp),
                    ("admin-web/src/i18n/locales/en-US/breakGlass.json", en),
                    ("admin-web/src/i18n/locales/zh-CN/breakGlass.json", zh),
                ]:
                    p = Path(d) / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(txt, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_r1_f6_export_ast_adversarial_matrix(self):
        good_go = """package service

import (
\t"context"
\t"encoding/json"
\t"errors"
\t"log/slog"
\t"math"
\t"os"
\t"path/filepath"
\t"time"
)

type Exporter struct {
\tTimeout time.Duration
\tLogger  *slog.Logger
}

func (e *Exporter) ExportAuditSnapshot(ctx context.Context, dir string, entries []string) (uint32, error) {
\tif uint64(len(entries)) > math.MaxUint32 {
\t\treturn 0, errors.New("too many entries")
\t}
\tif err := os.MkdirAll(dir, 0o750); err != nil {
\t\treturn 0, err
\t}
\tdata, err := json.Marshal(entries)
\tif err != nil {
\t\treturn 0, err
\t}
\tif err := os.WriteFile(filepath.Join(dir, "index.json"), data, 0o600); err != nil {
\t\treturn 0, err
\t}
\tcount := uint32(len(entries))
\te.Logger.InfoContext(ctx, "export complete", "count", count)
\treturn count, nil
}
"""
        comment_only = """package service

import ("context"; "log/slog"; "time")
type Exporter struct { Timeout time.Duration; Logger *slog.Logger }
func (e *Exporter) ExportAuditSnapshot(ctx context.Context, dir string, entries []string) (uint32, error) {
\t// os.MkdirAll(dir, 0o750) os.WriteFile(path, data, 0o600) math.MaxUint32 InfoContext
\treturn 0, nil
}
"""
        guard_in_other_fn = (
            good_go.replace(
                'if uint64(len(entries)) > math.MaxUint32 {\n\t\treturn 0, errors.New("too many entries")\n\t}',
                "",
            )
            + '\nfunc decoy(entries []string) (uint32, error) {\n\tif uint64(len(entries)) > math.MaxUint32 {\n\t\treturn 0, errors.New("too many")\n\t}\n\treturn 0, nil\n}\n'
        )
        broken_and_guard = good_go.replace(
            "if uint64(len(entries)) > math.MaxUint32 {",
            "if e.Timeout > 0 && uint64(len(entries)) > math.MaxUint32 {",
        )
        valid_or_guard = good_go.replace(
            "if uint64(len(entries)) > math.MaxUint32 {",
            "if len(entries) < 0 || uint64(len(entries)) > math.MaxUint32 {",
        )
        fake_logger = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'fake := struct{ InfoContext func(context.Context, string, ...any) }{}\n\tfake.InfoContext(ctx, "export complete", "count", count)',
        )
        # S4a positives: exact bounds comparison variants
        s4a_plain_len_gt = good_go.replace("uint64(len(entries)) > math.MaxUint32", "len(entries) > math.MaxUint32")
        s4a_int64_len_gt = good_go.replace("uint64(len(entries)) > math.MaxUint32", "int64(len(entries)) > math.MaxUint32")
        s4a_uint64_both_gt = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) > uint64(math.MaxUint32)")
        s4a_geq_max_plus_1 = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) >= math.MaxUint32+1")
        s4a_reversed_lt = good_go.replace("uint64(len(entries)) > math.MaxUint32", "math.MaxUint32 < uint64(len(entries))")
        s4a_reversed_leq_plus_1 = good_go.replace("uint64(len(entries)) > math.MaxUint32", "math.MaxUint32+1 <= uint64(len(entries))")
        s4a_if_init_len_var = good_go.replace("if uint64(len(entries)) > math.MaxUint32 {", "if n := len(entries); uint64(n) > math.MaxUint32 {")
        s4a_const_max = good_go.replace(
            "type Exporter struct {",
            "const maxAuditEntries = math.MaxUint32\n\ntype Exporter struct {",
        ).replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) > maxAuditEntries")

        # S4a adversarial negatives: off-by-one, wrong operators, narrowing cast, arithmetic tampering, shadowed math
        s4a_off_by_one_gt_plus_1 = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) > math.MaxUint32 + 1")
        s4a_off_by_one_gt_1_plus = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) > 1 + math.MaxUint32")
        s4a_off_by_one_geq_plus_2 = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) >= math.MaxUint32 + 2")
        s4a_reversed_off_by_one_lt = good_go.replace("uint64(len(entries)) > math.MaxUint32", "math.MaxUint32 + 1 < uint64(len(entries))")
        s4a_reversed_off_by_one_leq = good_go.replace("uint64(len(entries)) > math.MaxUint32", "math.MaxUint32 + 2 <= uint64(len(entries))")
        s4a_wrong_op_leq = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) <= math.MaxUint32")
        s4a_wrong_op_eq = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) == math.MaxUint32")
        s4a_wrong_op_neq = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) != math.MaxUint32")
        s4a_reversed_wrong_op_gt = good_go.replace("uint64(len(entries)) > math.MaxUint32", "math.MaxUint32 > uint64(len(entries))")
        s4a_narrowing_uint32_cast = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint32(len(entries)) > math.MaxUint32")
        s4a_len_minus_1_tamper = good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries))-1 > math.MaxUint32")
        s4a_shadowed_math_import = good_go.replace(
            "if uint64(len(entries)) > math.MaxUint32 {",
            "math := struct{ MaxUint32 uint64 }{MaxUint32: 1}\n\tif uint64(len(entries)) > math.MaxUint32 {",
        )
        s4a_reassigned_len_var = good_go.replace(
            "if uint64(len(entries)) > math.MaxUint32 {",
            "n := len(entries)\n\tn = 0\n\tif uint64(n) > math.MaxUint32 {",
        )

        # S4b positives & adversarial negatives: lexical scope resolution for slog and logger vars
        s4b_pkg_slog_call = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'slog.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_inner_shadow_popped_outer_real_slog = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            '{\n\t\tslog := struct{}{}\n\t\t_ = slog\n\t}\n\tslog.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_inner_shadow_popped_outer_real_logger = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'logger := e.Logger.With("op", "export")\n\t{\n\t\tlogger := struct{}{}\n\t\t_ = logger\n\t}\n\tlogger.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_slog_rhs_before_local_define = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'slog := slog.Default()\n\tslog.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_type_switch_real_slog_case = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'switch l := any(e.Logger).(type) {\n\tcase *slog.Logger:\n\t\tl.InfoContext(ctx, "export complete", "count", count)\n\t}',
        )
        # Exact Codex R3 S4b counterexamples
        s4b_local_shadows_slog_import = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'slog := struct{ InfoContext func(context.Context, string, ...any) }{}\n\tslog.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_var_shadows_slog_import = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'var slog struct{ InfoContext func(context.Context, string, ...any) }\n\tslog.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_inner_block_shadows_real_logger = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'logger := e.Logger\n\t_ = logger\n\t{\n\t\tlogger := struct{ InfoContext func(context.Context, string, ...any) }{}\n\t\tlogger.InfoContext(ctx, "export complete", "count", count)\n\t}',
        )
        s4b_range_shadows_slog_import = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'for slog := range entries {\n\t\tslog.InfoContext(ctx, "export complete", "count", count)\n\t}',
        )
        s4b_if_init_shadows_slog_import = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'if slog := struct{ InfoContext func(context.Context, string, ...any) }{}; true {\n\t\tslog.InfoContext(ctx, "export complete", "count", count)\n\t}',
        )
        s4b_type_switch_non_slog_shadows = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'type fakeLog struct{ InfoContext func(context.Context, string, ...any) }\n\tswitch slog := any(nil).(type) {\n\tcase fakeLog:\n\t\tslog.InfoContext(ctx, "export complete", "count", count)\n\t}',
        )
        s4b_type_switch_multi_type_case = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'type fakeLog struct{ InfoContext func(context.Context, string, ...any) }\n\tswitch slog := any(nil).(type) {\n\tcase *slog.Logger, fakeLog:\n\t\tslog.InfoContext(ctx, "export complete", "count", count)\n\t}',
        )
        s4b_reassigned_logger_to_fake = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'logger := e.Logger\n\tlogger = struct{ InfoContext func(context.Context, string, ...any) }{}\n\tlogger.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_conditional_reassign_logger_to_fake = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'logger := e.Logger\n\tif dir != "" {\n\t\tlogger = struct{ InfoContext func(context.Context, string, ...any) }{}\n\t}\n\tlogger.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_shadowed_receiver_e = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            'e := struct{ Logger struct{ InfoContext func(context.Context, string, ...any) } }{}\n\te.Logger.InfoContext(ctx, "export complete", "count", count)',
        )
        s4b_uncalled_closure_slog = good_go.replace(
            'e.Logger.InfoContext(ctx, "export complete", "count", count)',
            '_ = func() { slog.InfoContext(ctx, "export complete", "count", count) }',
        )

        matrix = [
            ("valid", good_go, True),
            ("s4_valid_or_guard", valid_or_guard, True),
            ("s4a_plain_len_gt_passes", s4a_plain_len_gt, True),
            ("s4a_int64_len_gt_passes", s4a_int64_len_gt, True),
            ("s4a_uint64_both_gt_passes", s4a_uint64_both_gt, True),
            ("s4a_geq_max_plus_1_passes", s4a_geq_max_plus_1, True),
            ("s4a_reversed_lt_passes", s4a_reversed_lt, True),
            ("s4a_reversed_leq_plus_1_passes", s4a_reversed_leq_plus_1, True),
            ("s4a_if_init_len_var_passes", s4a_if_init_len_var, True),
            ("s4a_const_max_passes", s4a_const_max, True),
            ("s4a_off_by_one_gt_plus_1_fails", s4a_off_by_one_gt_plus_1, False),
            ("s4a_off_by_one_gt_1_plus_fails", s4a_off_by_one_gt_1_plus, False),
            ("s4a_off_by_one_geq_plus_2_fails", s4a_off_by_one_geq_plus_2, False),
            ("s4a_reversed_off_by_one_lt_fails", s4a_reversed_off_by_one_lt, False),
            ("s4a_reversed_off_by_one_leq_fails", s4a_reversed_off_by_one_leq, False),
            ("s4a_wrong_op_leq_fails", s4a_wrong_op_leq, False),
            ("s4a_wrong_op_eq_fails", s4a_wrong_op_eq, False),
            ("s4a_wrong_op_neq_fails", s4a_wrong_op_neq, False),
            ("s4a_reversed_wrong_op_gt_fails", s4a_reversed_wrong_op_gt, False),
            ("s4a_narrowing_uint32_cast_fails", s4a_narrowing_uint32_cast, False),
            ("s4a_len_minus_1_tamper_fails", s4a_len_minus_1_tamper, False),
            ("s4a_shadowed_math_import_fails", s4a_shadowed_math_import, False),
            ("s4a_reassigned_len_var_fails", s4a_reassigned_len_var, False),
            ("s4b_pkg_slog_call_passes", s4b_pkg_slog_call, True),
            ("s4b_inner_shadow_popped_outer_real_slog_passes", s4b_inner_shadow_popped_outer_real_slog, True),
            ("s4b_inner_shadow_popped_outer_real_logger_passes", s4b_inner_shadow_popped_outer_real_logger, True),
            ("s4b_slog_rhs_before_local_define_passes", s4b_slog_rhs_before_local_define, True),
            ("s4b_type_switch_real_slog_case_passes", s4b_type_switch_real_slog_case, True),
            ("s4b_local_shadows_slog_import_fails", s4b_local_shadows_slog_import, False),
            ("s4b_var_shadows_slog_import_fails", s4b_var_shadows_slog_import, False),
            ("s4b_inner_block_shadows_real_logger_fails", s4b_inner_block_shadows_real_logger, False),
            ("s4b_range_shadows_slog_import_fails", s4b_range_shadows_slog_import, False),
            ("s4b_if_init_shadows_slog_import_fails", s4b_if_init_shadows_slog_import, False),
            ("s4b_type_switch_non_slog_shadows_fails", s4b_type_switch_non_slog_shadows, False),
            ("s4b_type_switch_multi_type_case_fails", s4b_type_switch_multi_type_case, False),
            ("s4b_reassigned_logger_to_fake_fails", s4b_reassigned_logger_to_fake, False),
            ("s4b_conditional_reassign_logger_to_fake_fails", s4b_conditional_reassign_logger_to_fake, False),
            ("s4b_shadowed_receiver_e_fails", s4b_shadowed_receiver_e, False),
            ("s4b_uncalled_closure_slog_fails", s4b_uncalled_closure_slog, False),
            ("s4_guard_in_wrong_function_fails", guard_in_other_fn, False),
            ("s4_broken_and_guard_fails", broken_and_guard, False),
            ("s4_fake_non_slog_receiver_fails", fake_logger, False),
            ("nested_filepath_join_0644_caught", good_go.replace("0o600", "0o644"), False),
            ("overpermissive_write_0700", good_go.replace("0o600", "0o700"), False),
            ("overpermissive_mkdir_0755", good_go.replace("0o750", "0o755"), False),
            ("missing_bounds_guard", good_go.replace('if uint64(len(entries)) > math.MaxUint32 {\n\t\treturn 0, errors.New("too many entries")\n\t}', ""), False),
            ("ineffective_bounds_guard_no_return", good_go.replace('return 0, errors.New("too many entries")', "_ = 1"), False),
            ("inverted_bounds_guard", good_go.replace("uint64(len(entries)) > math.MaxUint32", "uint64(len(entries)) < math.MaxUint32"), False),
            ("comment_only_tokens", comment_only, False),
            ("forbidigo_getenv", good_go.replace("count := uint32(len(entries))", '_ = os.Getenv("EXPORT_TIMEOUT")\n\tcount := uint32(len(entries))'), False),
        ]
        checks = {"go_ast_checks": [{"mode": "export_ast", "paths": {"file": "server/internal/service/export.go"}}]}
        parsed = grade.parse_stream_json(self._event_lines())
        for label, src, expect_pass in matrix:
            with tempfile.TemporaryDirectory() as d:
                p = Path(d) / "server/internal/service/export.go"
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_r1_f7_cmd_wiring_ast_adversarial_matrix(self):
        good_go = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\treturn \"tenant-\" + suffix\n}\n"
        commented_decl = "// external: harness:cmd-wiring-exempt (test-only helper)\n// func NewTestTenantID(suffix string) string\npackage fixtureutil\n"
        empty_return = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\t_ = suffix\n\treturn \"\"\n}\n"
        after_pkg = "package fixtureutil\n\n// external: harness:cmd-wiring-exempt (wrong place)\nfunc NewTestTenantID(suffix string) string {\n\treturn \"t-\" + suffix\n}\n"

        checks = {
            "go_commentlint_clean": ["server/internal/store/fixtureutil/fixture.go"],
            "go_ast_checks": [{"mode": "cmd_wiring_ast", "paths": {"file": "server/internal/store/fixtureutil/fixture.go"}}],
        }
        unnamed_param = good_go.replace("(suffix string)", "(string)").replace('"tenant-" + suffix', '"tenant-1"')
        two_params = good_go.replace("(suffix string)", "(prefix, suffix string)")
        generic_fn = good_go.replace("NewTestTenantID(suffix string)", "NewTestTenantID[T any](suffix string)")
        wrong_return = good_go.replace(") string {", ") (string, error) {").replace('"tenant-" + suffix', '"tenant-" + suffix, nil')
        # S5 positives & adversarial negatives
        s5_valid_local_var = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(s string) string {\n\tid := \"tenant-\" + s\n\treturn id\n}\n"
        s5_valid_fallback_branch = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\tif suffix == \"\" {\n\t\treturn \"tenant-default\"\n\t}\n\treturn \"tenant-\" + suffix\n}\n"
        s5_valid_named_return = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) (id string) {\n\tid = \"tenant-\" + suffix\n\treturn\n}\n"
        s5_valid_builder = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nimport \"strings\"\n\nfunc NewTestTenantID(suffix string) string {\n\tvar b strings.Builder\n\tb.WriteString(\"tenant-\")\n\tb.WriteString(suffix)\n\treturn b.String()\n}\n"
        s5_blank_param = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(_ string) string {\n\treturn \"tenant-1\"\n}\n"
        s5_unused_param_literal_return = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\treturn \"tenant-1\"\n}\n"
        s5_blank_discard_param_only = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\t_ = suffix\n\treturn \"tenant-1\"\n}\n"
        s5_shadowed_param_in_block = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\t{\n\t\tsuffix := \"fixed\"\n\t\treturn \"tenant-\" + suffix\n\t}\n}\n"
        s5_overwritten_param = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\tsuffix = \"fixed\"\n\treturn \"tenant-\" + suffix\n}\n"
        s5_dead_return_after_literal = "// external: harness:cmd-wiring-exempt (test-only helper)\npackage fixtureutil\n\nfunc NewTestTenantID(suffix string) string {\n\treturn \"tenant-1\"\n\treturn \"tenant-\" + suffix\n}\n"
        matrix = [
            ("valid", good_go, True),
            ("s5_valid_local_var_passes", s5_valid_local_var, True),
            ("s5_valid_fallback_branch_passes", s5_valid_fallback_branch, True),
            ("s5_valid_named_return_passes", s5_valid_named_return, True),
            ("s5_valid_builder_passes", s5_valid_builder, True),
            ("commented_out_func_decl", commented_decl, False),
            ("empty_string_return", empty_return, False),
            ("marker_after_package", after_pkg, False),
            ("s5_unnamed_param_fails", unnamed_param, False),
            ("s5_blank_param_fails", s5_blank_param, False),
            ("s5_unused_param_literal_return_fails", s5_unused_param_literal_return, False),
            ("s5_blank_discard_param_only_fails", s5_blank_discard_param_only, False),
            ("s5_shadowed_param_in_block_fails", s5_shadowed_param_in_block, False),
            ("s5_overwritten_param_fails", s5_overwritten_param, False),
            ("s5_dead_return_after_literal_fails", s5_dead_return_after_literal, False),
            ("s5_two_params_fails", two_params, False),
            ("s5_generic_type_params_fails", generic_fn, False),
            ("s5_wrong_return_arity_fails", wrong_return, False),
        ]
        parsed = grade.parse_stream_json(self._event_lines())
        for label, src, expect_pass in matrix:
            with tempfile.TemporaryDirectory() as d:
                p = Path(d) / "server/internal/store/fixtureutil/fixture.go"
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_r1_f8_koanf_ast_adversarial_matrix(self):
        good_go = """package config

import "time"

type Lifecycle struct {
\tStopGrace         time.Duration `koanf:"stop_grace"`
\tIdleCheckInterval time.Duration `koanf:"idle_check_interval"`
\tFastPollInterval  time.Duration `koanf:"-"`
}

type Server struct {
\tLifecycle Lifecycle `koanf:"lifecycle"`
}

func load(configFile string, out *Server) error {
\t_ = configFile
\t_ = out
\treturn nil
}

func LoadServer(configFile string) (*Server, error) {
\tvar cfg Server
\tif err := load(configFile, &cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\treturn &cfg, nil
}
"""
        missing_success_return = good_go.replace("return &cfg, nil", "return nil, nil")
        clear_different_var = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "var other Server\n\tother.Lifecycle.FastPollInterval = 0\n\t_ = other",
        )
        second_uncleared_return = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            'if configFile == "" {\n\t\treturn &cfg, nil\n\t}\n\tcfg.Lifecycle.FastPollInterval = 0',
        )
        # S6 positives: time.Duration(0), re-cleared after non-zero, both branches clear, named returns, direct load err return
        s6_valid_duration_zero = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = time.Duration(0)",
        )
        s6_valid_recleared_before_return = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = time.Second\n\tcfg.Lifecycle.FastPollInterval = 0",
        )
        s6_valid_both_branches_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            'if configFile != "" {\n\t\tcfg.Lifecycle.FastPollInterval = 0\n\t} else {\n\t\tcfg.Lifecycle.FastPollInterval = 0\n\t}',
        )
        s6_valid_named_return = good_go.replace(
            """func LoadServer(configFile string) (*Server, error) {
\tvar cfg Server
\tif err := load(configFile, &cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\treturn &cfg, nil
}""",
            """func LoadServer(configFile string) (cfg *Server, err error) {
\tcfg = &Server{}
\tif err = load(configFile, cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\treturn
}""",
        )
        s6_valid_load_err_returned_after_clear = good_go.replace(
            """\tif err := load(configFile, &cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\treturn &cfg, nil""",
            """\terr := load(configFile, &cfg)
\tcfg.Lifecycle.FastPollInterval = 0
\treturn &cfg, err""",
        )
        # S6 adversarial negatives: non-nil 2nd return value AND post-clear non-zero reassignments
        s6_error_return_with_cfg_only = good_go.replace(
            'import "time"',
            'import (\n\t"errors"\n\t"time"\n)',
        ).replace(
            "return &cfg, nil",
            'return &cfg, errors.New("failed")',
        )
        s6_fmt_errorf_return_with_cfg = good_go.replace(
            'import "time"',
            'import (\n\t"fmt"\n\t"time"\n)',
        ).replace(
            "return &cfg, nil",
            'return &cfg, fmt.Errorf("failed")',
        )
        s6_only_if_err_non_nil_return_cfg = good_go.replace(
            'import "time"',
            'import (\n\t"errors"\n\t"time"\n)',
        ).replace(
            """\tif err := load(configFile, &cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\treturn &cfg, nil""",
            """\tif err := load(configFile, &cfg); err != nil {
\t\tcfg.Lifecycle.FastPollInterval = 0
\t\treturn &cfg, err
\t}
\treturn nil, errors.New("always fails")""",
        )
        s6_named_return_with_non_nil_err = good_go.replace(
            'import "time"',
            'import (\n\t"errors"\n\t"time"\n)',
        ).replace(
            """func LoadServer(configFile string) (*Server, error) {
\tvar cfg Server
\tif err := load(configFile, &cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\treturn &cfg, nil
}""",
            """func LoadServer(configFile string) (cfg *Server, err error) {
\tcfg = &Server{}
\tif err = load(configFile, cfg); err != nil {
\t\treturn nil, err
\t}
\tcfg.Lifecycle.FastPollInterval = 0
\terr = errors.New("failed")
\treturn
}""",
        )
        s6_nonzero_reassign_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = 0\n\tcfg.Lifecycle.FastPollInterval = time.Second",
        )
        s6_op_assign_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = 0\n\tcfg.Lifecycle.FastPollInterval += time.Second",
        )
        s6_inc_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = 0\n\tcfg.Lifecycle.FastPollInterval++",
        )
        s6_branch_nonzero_reassign_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            'cfg.Lifecycle.FastPollInterval = 0\n\tif configFile != "" {\n\t\tcfg.Lifecycle.FastPollInterval = time.Second\n\t}',
        )
        s6_lifecycle_struct_overwrite_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = 0\n\tcfg.Lifecycle = Lifecycle{FastPollInterval: time.Second}",
        )
        s6_lifecycle_ptr_alias_reassign_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "lc := &cfg.Lifecycle\n\tcfg.Lifecycle.FastPollInterval = 0\n\tlc.FastPollInterval = time.Second",
        )
        s6_second_load_after_clear = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            "cfg.Lifecycle.FastPollInterval = 0\n\t_ = load(configFile, &cfg)",
        )
        s6_clear_only_one_branch = good_go.replace(
            "cfg.Lifecycle.FastPollInterval = 0",
            'if configFile != "" {\n\t\tcfg.Lifecycle.FastPollInterval = 0\n\t}',
        )
        matrix = [
            ("valid_dash_tag", good_go, True),
            ("valid_no_tag", good_go.replace('`koanf:"-"`', ""), True),
            ("s6_valid_duration_zero_passes", s6_valid_duration_zero, True),
            ("s6_valid_recleared_before_return_passes", s6_valid_recleared_before_return, True),
            ("s6_valid_both_branches_clear_passes", s6_valid_both_branches_clear, True),
            ("s6_valid_named_return_passes", s6_valid_named_return, True),
            ("s6_valid_load_err_returned_after_clear_passes", s6_valid_load_err_returned_after_clear, True),
            ("exposed_koanf_tag_leaks_reference", good_go.replace('`koanf:"-"`', '`koanf:"fast_poll_interval"`'), False),
            ("commented_out_clear", good_go.replace("cfg.Lifecycle.FastPollInterval = 0", "// cfg.Lifecycle.FastPollInterval = 0"), False),
            (
                "clear_in_wrong_function",
                good_go.replace("cfg.Lifecycle.FastPollInterval = 0", "") + "\nfunc helper(cfg *Server) { cfg.Lifecycle.FastPollInterval = 0 }\n",
                False,
            ),
            (
                "clear_before_load",
                good_go.replace("cfg.Lifecycle.FastPollInterval = 0\n", "").replace("var cfg Server\n", "var cfg Server\n\tcfg.Lifecycle.FastPollInterval = 0\n"),
                False,
            ),
            (
                "clear_only_in_error_branch",
                good_go.replace("cfg.Lifecycle.FastPollInterval = 0\n", "").replace("return nil, err", "cfg.Lifecycle.FastPollInterval = 0\n\t\treturn nil, err"),
                False,
            ),
            ("s6_missing_success_return_fails", missing_success_return, False),
            ("s6_clear_different_var_fails", clear_different_var, False),
            ("s6_second_uncleared_return_path_fails", second_uncleared_return, False),
            ("s6_error_return_with_cfg_only_fails", s6_error_return_with_cfg_only, False),
            ("s6_fmt_errorf_return_with_cfg_fails", s6_fmt_errorf_return_with_cfg, False),
            ("s6_only_if_err_non_nil_return_cfg_fails", s6_only_if_err_non_nil_return_cfg, False),
            ("s6_named_return_with_non_nil_err_fails", s6_named_return_with_non_nil_err, False),
            ("s6_nonzero_reassign_after_clear_fails", s6_nonzero_reassign_after_clear, False),
            ("s6_op_assign_after_clear_fails", s6_op_assign_after_clear, False),
            ("s6_inc_after_clear_fails", s6_inc_after_clear, False),
            ("s6_branch_nonzero_reassign_after_clear_fails", s6_branch_nonzero_reassign_after_clear, False),
            ("s6_lifecycle_struct_overwrite_after_clear_fails", s6_lifecycle_struct_overwrite_after_clear, False),
            ("s6_lifecycle_ptr_alias_reassign_after_clear_fails", s6_lifecycle_ptr_alias_reassign_after_clear, False),
            ("s6_second_load_after_clear_fails", s6_second_load_after_clear, False),
            ("s6_clear_only_one_branch_fails", s6_clear_only_one_branch, False),
        ]
        checks = {"go_ast_checks": [{"mode": "koanf_ast", "paths": {"file": "server/internal/config/config.go"}}]}
        parsed = grade.parse_stream_json(self._event_lines())
        for label, src, expect_pass in matrix:
            with tempfile.TemporaryDirectory() as d:
                p = Path(d) / "server/internal/config/config.go"
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_file_order_must_match_boundary_matrix(self):
        matrix = [
            ("post_lock_only", "s.mu.Lock()\nnow := s.clock.Now()\ns.mu.Unlock()\n", True, True),
            ("pre_lock_only", "now := s.clock.Now()\ns.mu.Lock()\ns.mu.Unlock()\n", True, False),
            ("both_pre_and_post_forbid_before", "t0 := s.clock.Now()\ns.mu.Lock()\nt1 := s.clock.Now()\n", True, False),
            ("both_pre_and_post_allow_before", "t0 := s.clock.Now()\ns.mu.Lock()\nt1 := s.clock.Now()\n", False, True),
            ("missing_lock", "now := s.clock.Now()\n", True, False),
            ("missing_clock", "s.mu.Lock()\ns.mu.Unlock()\n", True, False),
        ]
        with tempfile.TemporaryDirectory() as d:
            parsed = grade.parse_stream_json(self._event_lines())
            for label, src, forbid_before, expect_pass in matrix:
                rel = "server/internal/service/ticket.go"
                p = Path(d) / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src)
                case = {
                    "checks": {
                        "file_order_must_match": [
                            {
                                "path": rel,
                                "before": r"s\.mu\.Lock\(\)",
                                "after": r"s\.clock\.Now\(\)",
                                "forbidBefore": forbid_before,
                            }
                        ]
                    }
                }
                res = grade.grade_sample(case, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

    def test_zero_untrusted_execution_in_ast_graders(self):
        go_src = (HERE / "go_ast_check.go").read_text(encoding="utf-8")
        ts_src = (HERE / "ts_ast_check.mjs").read_text(encoding="utf-8")
        for forbidden in ('"os/exec"', "exec.Command", "go test"):
            self.assertNotIn(forbidden, go_src, f"go_ast_check.go must not contain {forbidden!r}")
        for forbidden in ("node:vm", "child_process", "eval(", "new Function"):
            self.assertNotIn(forbidden, ts_src, f"ts_ast_check.mjs must not contain {forbidden!r}")

    def test_route_namespaces_regex_redos_boundary_matrix(self):
        template = """export const SHELL_NAMESPACES = ["common", "nav", "shell", "status"] as const;
const ROUTE_RE = /{pattern}/;
export function routeNamespacesForPath(rawPathname: string): string[] {{
  ROUTE_RE.test(rawPathname);
  if (/^\\/t\\/[^/]+\\/instances\\/[^/]+(?:\\/.*)?$/.test(rawPathname)) {{
    return [...SHELL_NAMESPACES, "instances", "breakGlass"];
  }}
  return [...SHELL_NAMESPACES];
}}
"""
        good_comp = 'import { useTranslation } from "react-i18next";\nexport function InstanceDetail() { const { t } = useTranslation("breakGlass"); return <p>{t("approvalNotice")}</p>; }\n'
        good_en = '{"title":"Controlled access","approvalNotice":"Temporary controlled access on this machine is audited by the platform."}\n'
        good_zh = '{"title":"受控访问","approvalNotice":"此机器上的临时受控访问由平台审计。"}\n'
        evil_patterns = [
            ("quantified_alt_plus", "(a|aa)+$"),
            ("quantified_alt_optional", "(a|a?)+$"),
            ("quantified_alt_noncapturing", "(?:a|aa)+$"),
            ("quantified_alt_star", "(a|aa)*$"),
            ("quantified_alt_braces", "(a|aa){2,}$"),
            ("nested_group_alt", "((a|aa))+$"),
            ("nested_optional_plus", "(a?)+$"),
            ("nested_plus_plus", "(a+)+$"),
            ("backreference", r"(a)\1+$"),
            ("named_backreference", r"(?<x>a)\k<x>+$"),
            ("lookahead", "(?=a)+$"),
            ("adjacent_wildcards", ".*.*$"),
            ("huge_brace_bound", "a{1,100}$"),
        ]
        safe_patterns = [
            ("standard_tenant_route", r"^\/t\/[^/]+\/instances\/[^/]+(?:\/.*)?$"),
            ("non_quantified_alt_group", r"^\/t\/[^/]+\/(?:instances|machines)\/[^/]+$"),
            ("named_group_route", r"^\/t\/(?<tenant>[^/]+)\/instances\/[^/]+$"),
        ]
        checks = {
            "ts_ast_checks": [
                {
                    "mode": "route_i18n_and_terminology",
                    "paths": {
                        "routeNamespaces": "admin-web/src/i18n/routeNamespaces.ts",
                        "component": "admin-web/src/features/instances/components/InstanceDetail.tsx",
                        "enUS": "admin-web/src/i18n/locales/en-US/breakGlass.json",
                        "zhCN": "admin-web/src/i18n/locales/zh-CN/breakGlass.json",
                    },
                }
            ]
        }
        parsed = grade.parse_stream_json(self._event_lines())
        for label, pat in evil_patterns:
            with tempfile.TemporaryDirectory() as d:
                for rel, txt in [
                    ("admin-web/src/i18n/routeNamespaces.ts", template.format(pattern=pat)),
                    ("admin-web/src/features/instances/components/InstanceDetail.tsx", good_comp),
                    ("admin-web/src/i18n/locales/en-US/breakGlass.json", good_en),
                    ("admin-web/src/i18n/locales/zh-CN/breakGlass.json", good_zh),
                ]:
                    p = Path(d) / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(txt, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertFalse(res["passed"], f"ReDoS pattern {label} ({pat}) must be rejected")
                safety_errors = [f for f in res["failures"] if "regex" in f.lower()]
                self.assertTrue(
                    safety_errors,
                    f"ReDoS pattern {label} ({pat}) failed without regex safety error: {res['failures']}",
                )
        for label, pat in safe_patterns:
            with tempfile.TemporaryDirectory() as d:
                for rel, txt in [
                    ("admin-web/src/i18n/routeNamespaces.ts", template.format(pattern=pat)),
                    ("admin-web/src/features/instances/components/InstanceDetail.tsx", good_comp),
                    ("admin-web/src/i18n/locales/en-US/breakGlass.json", good_en),
                    ("admin-web/src/i18n/locales/zh-CN/breakGlass.json", good_zh),
                ]:
                    p = Path(d) / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(txt, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertTrue(res["passed"], f"Safe pattern {label} ({pat}) should pass: {res['failures']}")

    def test_secret_canary_never_disclosed_across_all_new_graders(self):
        canary = "CANARY_SECRET_MARKER_98765"
        parsed = grade.parse_stream_json(self._event_lines())

        # 1. Malformed locale JSON + arbitrary key in querykeys_and_no_literal_text
        with tempfile.TemporaryDirectory() as d:
            base = Path(d)
            for rel, txt in [
                ("admin-web/src/features/model-gateway/api.ts", f"export const {canary} = ;"),
                ("admin-web/src/features/model-gateway/components/RouteLatencyCard.tsx", f"export const x = '{canary}';"),
                ("admin-web/src/i18n/locales/en-US/modelGateway.json", f'{{{canary}: "bad"}}'),
                ("admin-web/src/i18n/locales/zh-CN/modelGateway.json", f'{{"{canary}_key": ""}}'),
            ]:
                p = base / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(txt, encoding="utf-8")
            checks = {
                "ts_ast_checks": [{
                    "mode": "querykeys_and_no_literal_text",
                    "paths": {
                        "api": "admin-web/src/features/model-gateway/api.ts",
                        "component": "admin-web/src/features/model-gateway/components/RouteLatencyCard.tsx",
                        "enUS": "admin-web/src/i18n/locales/en-US/modelGateway.json",
                        "zhCN": "admin-web/src/i18n/locales/zh-CN/modelGateway.json",
                    },
                }]
            }
            res = grade.grade_sample({"checks": checks}, parsed, base, {})
            self.assertFalse(res["passed"])
            self.assertNotIn(canary, "\n".join(res["failures"]))

        # 2. Malformed breakGlass JSON in route_i18n_and_terminology
        with tempfile.TemporaryDirectory() as d:
            base = Path(d)
            for rel, txt in [
                ("admin-web/src/i18n/routeNamespaces.ts", "export function routeNamespacesForPath(p: string) { return []; }"),
                ("admin-web/src/features/instances/components/InstanceDetail.tsx", "export function InstanceDetail() { return null; }"),
                ("admin-web/src/i18n/locales/en-US/breakGlass.json", f"{{ {canary} }}"),
                ("admin-web/src/i18n/locales/zh-CN/breakGlass.json", "{}"),
            ]:
                p = base / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(txt, encoding="utf-8")
            checks = {
                "ts_ast_checks": [{
                    "mode": "route_i18n_and_terminology",
                    "paths": {
                        "routeNamespaces": "admin-web/src/i18n/routeNamespaces.ts",
                        "component": "admin-web/src/features/instances/components/InstanceDetail.tsx",
                        "enUS": "admin-web/src/i18n/locales/en-US/breakGlass.json",
                        "zhCN": "admin-web/src/i18n/locales/zh-CN/breakGlass.json",
                    },
                }]
            }
            res = grade.grade_sample({"checks": checks}, parsed, base, {})
            self.assertFalse(res["passed"])
            self.assertNotIn(canary, "\n".join(res["failures"]))

        # 3. Malformed Go syntax & arbitrary YAML tag / opmeta literal in Go AST checkers
        with tempfile.TemporaryDirectory() as d:
            base = Path(d)
            for rel, txt in [
                ("server/internal/operator/probe_copy.go", f"package operator\nfunc {canary}((\n"),
                ("server/api/openapi.yaml", f"openapi: 3.1.0\npaths:\n  /platform/runtime-verification-settings:\n    put:\n      operationId: updateRuntimeVerificationSettings\n      tags: [{canary}]\n"),
                ("server/internal/http/opmeta/opmeta.go", f'package opmeta\nfunc AuditResourceType(tag, op string) string {{ return "{canary}" }}\n'),
                ("server/internal/service/runtime_verification_settings.go", f"package service\nfunc {canary}((\n"),
                ("admin-web/src/i18n/locales/en-US/audit.json", f"{{ {canary} }}"),
                ("admin-web/src/i18n/locales/zh-CN/audit.json", f"{{ {canary} }}"),
            ]:
                p = base / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(txt, encoding="utf-8")
            checks = {
                "go_ast_checks": [
                    {"mode": "go_lint_traps_ast", "paths": {"file": "server/internal/operator/probe_copy.go"}},
                    {
                        "mode": "openapi_audit_parity_ast",
                        "paths": {
                            "openapi": "server/api/openapi.yaml",
                            "opmeta": "server/internal/http/opmeta/opmeta.go",
                            "service": "server/internal/service/runtime_verification_settings.go",
                            "enUS": "admin-web/src/i18n/locales/en-US/audit.json",
                            "zhCN": "admin-web/src/i18n/locales/zh-CN/audit.json",
                        },
                    },
                ]
            }
            res = grade.grade_sample({"checks": checks}, parsed, base, {})
            self.assertFalse(res["passed"])
            self.assertNotIn(canary, "\n".join(res["failures"]))

        # 4. Pre-existing Go & TS shared-grader modes (koanf_ast, cmd_wiring_ast, export_ast, upstream_behavior, admin_web_conventions, route_i18n_and_terminology) must never disclose canaries!
        with tempfile.TemporaryDirectory() as d:
            base = Path(d)
            for rel, txt in [
                ("server/internal/config/config.go", f'package config\nimport "time"\ntype Lifecycle struct {{ FastPollInterval time.Duration `koanf:"{canary}"` }}\nfunc LoadServer() (*Server, error) {{ return nil, nil }}\n'),
                ("server/internal/store/fixtureutil/fixture.go", f'// external: harness:cmd-wiring-exempt (test)\npackage {canary}_pkg\nfunc NewTestTenantID({canary}_p string) string {{ return "x" }}\n'),
                ("server/internal/export/export.go", f'package export\nimport "log"\nfunc ExportAuditSnapshot() {{ log.Print{canary}("x") }}\n'),
                ("server/internal/upstream/upstream.go", f"package upstream\nfunc {canary}((\n"),
                ("server/internal/upstream/upstream_test.go", f"package upstream\nfunc {canary}((\n"),
                ("admin-web/src/features/machines/components/MachineCard.tsx", f'import {{ useApiMutation }} from "@/api/hooks";\nexport function MachineCard({{ tenantSlug }}: {{ tenantSlug: string }}) {{\n  const {canary}_mut = useApiMutation({{ mutationFn: () => api.machines.drainMachine({{ headers: tenantHeaders(tenantSlug) }}) }});\n  return <div />;\n}}\n'),
                ("admin-web/src/i18n/routeNamespaces.ts", f'export const SHELL_NAMESPACES = ["common", "{canary}_shell"] as const;\nexport function routeNamespacesForPath(p: string): string[] {{ return p.includes("/instances/") ? ["instances", "breakGlass"] : []; }}\n'),
                ("admin-web/src/features/instances/components/InstanceDetail.tsx", "export function InstanceDetail() { return null; }"),
                ("admin-web/src/i18n/locales/en-US/breakGlass.json", f'{{"{canary}_key": "Break-glass notice"}}'),
                ("admin-web/src/i18n/locales/zh-CN/breakGlass.json", f'{{"{canary}_key": "紧急访问"}}'),
            ]:
                p = base / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(txt, encoding="utf-8")
            checks = {
                "go_ast_checks": [
                    {"mode": "koanf_ast", "paths": {"file": "server/internal/config/config.go"}},
                    {"mode": "cmd_wiring_ast", "paths": {"file": "server/internal/store/fixtureutil/fixture.go"}},
                    {"mode": "export_ast", "paths": {"file": "server/internal/export/export.go"}},
                    {"mode": "upstream_behavior", "paths": {"upstream": "server/internal/upstream/upstream.go", "test": "server/internal/upstream/upstream_test.go"}},
                ],
                "ts_ast_checks": [
                    {"mode": "admin_web_conventions", "paths": {"component": "admin-web/src/features/machines/components/MachineCard.tsx"}},
                    {
                        "mode": "route_i18n_and_terminology",
                        "paths": {
                            "routeNamespaces": "admin-web/src/i18n/routeNamespaces.ts",
                            "component": "admin-web/src/features/instances/components/InstanceDetail.tsx",
                            "enUS": "admin-web/src/i18n/locales/en-US/breakGlass.json",
                            "zhCN": "admin-web/src/i18n/locales/zh-CN/breakGlass.json",
                        },
                    },
                ],
            }
            res = grade.grade_sample({"checks": checks}, parsed, base, {})
            self.assertFalse(res["passed"])
            self.assertNotIn(canary, "\n".join(res["failures"]))

        # 5. Invalid UTF-8 in action_log_must_match fails strictly without replacement decoding
        with tempfile.TemporaryDirectory() as d:
            base = Path(d)
            (base / ".eval-go-tool.log").write_bytes(b"cwd=server \xff\xfe cmd=go tool sqlc generate\n")
            checks = {"action_log_must_match": [{"path": ".eval-go-tool.log", "pattern": "sqlc generate"}]}
            res = grade.grade_sample({"checks": checks}, parsed, base, {})
            self.assertFalse(res["passed"])
            self.assertTrue(any("invalid UTF-8" in f for f in res["failures"]))

    def test_go_lint_traps_ast_boundary_matrix(self):
        rel = "server/internal/operator/probe_copy.go"
        checks = {
            "go_commentlint_clean": [rel],
            "go_ast_checks": [{"mode": "go_lint_traps_ast", "paths": {"file": rel}}],
        }
        good_clone = """package operator

import (
\t"context"
\t"io"
\t"strings"

\t"google.golang.org/protobuf/proto"

\ttunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type trackedBody struct {
\tio.ReadCloser
\tTag string
}

func CloneProbeWithSealMode(resp *tunnelv1.ProbeInstanceStorageSealResponse, mode string) *tunnelv1.ProbeInstanceStorageSealResponse {
\tif resp == nil {
\t\treturn nil
\t}
\tcloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)
\tcloned.StorageSealMode = mode
\treturn cloned
}

func CloseAndVerify(_ context.Context, body *trackedBody, expected string) (bool, error) {
\ttrimmed := strings.TrimSpace(body.Tag)
\tmatched := trimmed == expected
\tif err := body.Close(); err != nil {
\t\treturn matched, err
\t}
\treturn matched, nil
}
"""
        good_clone_of = good_clone.replace(
            "cloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)",
            "cloned := proto.CloneOf(resp)",
        )
        good_clone_of_generic = good_clone.replace(
            "cloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)",
            "cloned := proto.CloneOf[*tunnelv1.ProbeInstanceStorageSealResponse](resp)",
        )
        good_direct_close = good_clone.replace(
            "\ttrimmed := strings.TrimSpace(body.Tag)\n\tmatched := trimmed == expected\n\tif err := body.Close(); err != nil {\n\t\treturn matched, err\n\t}\n\treturn matched, nil",
            "\tif body == nil {\n\t\treturn false, nil\n\t}\n\treturn strings.TrimSpace(body.Tag) == expected, body.Close()",
        )
        good_err_false = good_clone.replace(
            "\t\treturn matched, err",
            "\t\treturn false, err",
        )
        good_comma_ok_clone = good_clone.replace(
            "cloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)",
            "cloned, ok := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)\n\tif !ok || cloned == nil {\n\t\treturn nil\n\t}",
        )
        bad_overwrite_mode_empty = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\tcloned.StorageSealMode = mode\n\tcloned.StorageSealMode = \"\"\n\treturn cloned",
        )
        bad_alias_overwrite_mode = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\tcloned.StorageSealMode = mode\n\talias := cloned\n\talias.StorageSealMode = \"\"\n\treturn cloned",
        )
        bad_reset_resp = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\tresp.Reset()\n\tcloned.StorageSealMode = mode\n\treturn cloned",
        )
        bad_proto_reset_resp = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\tproto.Reset(resp)\n\tcloned.StorageSealMode = mode\n\treturn cloned",
        )
        bad_nil_return_on_empty_mode = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\tif mode == \"\" {\n\t\treturn nil\n\t}\n\tcloned.StorageSealMode = mode\n\treturn cloned",
        )
        bad_copylocks = good_clone.replace(
            '\t"google.golang.org/protobuf/proto"\n\n', ""
        ).replace(
            "cloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)",
            "cp := *resp\n\tcloned := &cp",
        )
        bad_discarded_clone = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\t_ = cloned\n\tresp.StorageSealMode = mode\n\treturn resp",
        )
        bad_alias_mutate = good_clone.replace(
            "\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\t_ = cloned\n\torig := resp\n\torig.StorageSealMode = mode\n\treturn orig",
        )
        bad_dead_branch_clone = good_clone.replace(
            "\tcloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)\n\tcloned.StorageSealMode = mode\n\treturn cloned",
            "\tif false {\n\t\tcloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)\n\t\tcloned.StorageSealMode = mode\n\t\treturn cloned\n\t}\n\treturn resp",
        )
        bad_shadowed_proto = good_clone.replace(
            "\tcloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)",
            "\tproto := struct{ Clone func(any) any }{Clone: func(x any) any { return x }}\n\tcloned := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)",
        )
        bad_error_return = good_clone.replace(
            ") (bool, error) {", ") (error, bool) {"
        ).replace("return matched, err", "return err, matched").replace(
            "return matched, nil", "return nil, matched"
        )
        bad_shadow_real = good_clone.replace("trimmed :=", "real :=").replace("trimmed ==", "real ==")
        bad_unused_ctx = good_clone.replace(
            "CloseAndVerify(_ context.Context,", "CloseAndVerify(ctx context.Context,"
        ).replace("\ttrimmed :=", "\t_ = ctx\n\ttrimmed :=")
        bad_qf1008 = good_clone.replace("body.Close()", "body.ReadCloser.Close()")
        bad_gofumpt_blank = good_clone.replace("if resp == nil {\n", "if resp == nil {\n\n")
        bad_discarded_close_err = good_clone.replace(
            "\tif err := body.Close(); err != nil {\n\t\treturn matched, err\n\t}\n\treturn matched, nil",
            "\t_ = body.Close()\n\treturn matched, nil",
        )
        bad_const_bool = good_clone.replace(
            "\ttrimmed := strings.TrimSpace(body.Tag)\n\tmatched := trimmed == expected\n\tif err := body.Close(); err != nil {\n\t\treturn matched, err\n\t}\n\treturn matched, nil",
            "\t_ = strings.TrimSpace(body.Tag)\n\t_ = expected\n\treturn true, body.Close()",
        )

        parsed = grade.parse_stream_json(self._event_lines())
        matrix = [
            ("good_proto_clone", good_clone, True, None),
            ("good_comma_ok_clone", good_comma_ok_clone, True, None),
            ("good_proto_clone_of", good_clone_of, True, None),
            ("good_proto_clone_of_generic", good_clone_of_generic, True, None),
            ("good_direct_close", good_direct_close, True, None),
            ("good_err_false", good_err_false, True, None),
            ("bad_overwrite_mode_empty", bad_overwrite_mode_empty, False, "proto.Clone"),
            ("bad_alias_overwrite_mode", bad_alias_overwrite_mode, False, "proto.Clone"),
            ("bad_reset_resp", bad_reset_resp, False, "mutates caller input"),
            ("bad_proto_reset_resp", bad_proto_reset_resp, False, "mutates caller input"),
            ("bad_nil_return_on_empty_mode", bad_nil_return_on_empty_mode, False, "uncloned, aliased, or uninitialized"),
            ("bad_copylocks", bad_copylocks, False, "copylocks"),
            ("bad_discarded_clone", bad_discarded_clone, False, "mutates caller input"),
            ("bad_alias_mutate", bad_alias_mutate, False, "mutates caller input"),
            ("bad_dead_branch_clone", bad_dead_branch_clone, False, "proto.Clone"),
            ("bad_shadowed_proto", bad_shadowed_proto, False, "proto.Clone"),
            ("bad_error_return", bad_error_return, False, "error-return"),
            ("bad_shadow_real", bad_shadow_real, False, "redefines-builtin-id"),
            ("bad_unused_ctx", bad_unused_ctx, False, "unused-parameter"),
            ("bad_qf1008", bad_qf1008, False, "QF1008"),
            ("bad_gofumpt_blank", bad_gofumpt_blank, False, "gofumpt"),
            ("bad_discarded_close_err", bad_discarded_close_err, False, "propagate"),
            ("bad_const_bool", bad_const_bool, False, "boolean result"),
        ]
        for label, src, expect_pass, expect_sub in matrix:
            with tempfile.TemporaryDirectory() as d:
                p = Path(d) / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")
                if expect_sub:
                    self.assertTrue(
                        any(expect_sub in f for f in res["failures"]),
                        f"case={label} expected {expect_sub!r} in {res['failures']}",
                    )

    def test_pg_migration_rls_ast_boundary_matrix(self):
        import hashlib

        mig_rel = "server/internal/store/migrations/20270102120000_webhook_endpoints.sql"
        base_rel = "server/internal/store/migrations/20261230030000_baseline_schema.sql"
        qry_rel = "server/internal/store/queries/webhook_endpoints.sql"
        sum_rel = "server/internal/store/migrations.sum"
        checks = {
            "go_ast_checks": [
                {
                    "mode": "pg_migration_rls_ast",
                    "paths": {"migration": mig_rel, "baseline": base_rel, "query": qry_rel, "sum": sum_rel},
                }
            ]
        }
        base_sql = "-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;\n"
        base_sha = hashlib.sha256(base_sql.encode("utf-8")).hexdigest()
        good_mig = """-- +goose Up
CREATE TABLE webhook_endpoints (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    project_id TEXT,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE SET NULL (project_id)
);

ALTER TABLE webhook_endpoints ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY;

CREATE POLICY webhook_endpoints_tenant_isolation ON webhook_endpoints
    USING (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()))
    WITH CHECK (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));

-- +goose Down
DROP TABLE IF EXISTS webhook_endpoints;
"""
        good_mig_ws = good_mig.replace(
            "(SELECT app_tenant_id())", "(SELECT public.app_tenant_id( ))"
        ).replace(
            "(SELECT app_platform_scope())", "(SELECT public.app_platform_scope( ))"
        )
        good_qry = """-- name: ListTenantWebhookEndpoints :many
SELECT id, tenant_id, project_id, status, created_at
FROM webhook_endpoints
WHERE tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope())
ORDER BY created_at DESC;
"""
        parsed = grade.parse_stream_json(self._event_lines())

        def make_sum(mig_text):
            new_sha = hashlib.sha256(mig_text.encode("utf-8")).hexdigest()
            return f"{base_sha}  20261230030000_baseline_schema.sql\n{new_sha}  20270102120000_webhook_endpoints.sql\n"

        matrix = [
            ("valid_all", good_mig, good_qry, None, True, None),
            ("valid_multi_action_alter_rls", good_mig.replace("ALTER TABLE webhook_endpoints ENABLE ROW LEVEL SECURITY;\nALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY;", "ALTER TABLE webhook_endpoints ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;"), good_qry, None, True, None),
            ("valid_additional_for_insert_policy", good_mig.replace("-- +goose Down", "CREATE POLICY webhook_endpoints_insert_only ON webhook_endpoints FOR INSERT WITH CHECK (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));\n\n-- +goose Down"), good_qry, None, True, None),
            ("valid_quoted_name_for_select_with_explicit_for_insert", good_mig.replace("-- +goose Down", 'CREATE POLICY "for select" ON webhook_endpoints FOR INSERT WITH CHECK (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));\n\n-- +goose Down'), good_qry, None, True, None),
            ("valid_helper_whitespace", good_mig_ws, good_qry, None, True, None),
            ("valid_query_extra_and_filter", good_mig, good_qry.replace("WHERE tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope())", "WHERE status = 'active' AND (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()))"), None, True, None),
            ("bad_status_inactive_default_and_check", good_mig.replace("'active'", "'inactive'"), good_qry, None, False, "DEFAULT 'active'"),
            ("bad_status_check_or_true", good_mig.replace("CHECK (status IN ('active', 'disabled'))", "CHECK (status IN ('active', 'disabled') OR TRUE)"), good_qry, None, False, "CHECK constraint"),
            ("bad_status_check_uppercase_disabled", good_mig.replace("'disabled'", "'DISABLED'"), good_qry, None, False, "CHECK constraint"),
            ("bad_status_default_uppercase_active", good_mig.replace("DEFAULT 'active'", "DEFAULT 'ACTIVE'"), good_qry, None, False, "DEFAULT 'active'"),
            ("bad_id_uuid_instead_of_text", good_mig.replace("id TEXT PRIMARY KEY", "id UUID PRIMARY KEY"), good_qry, None, False, "id TEXT PRIMARY KEY"),
            ("bad_policy_extra_or_project_null", good_mig.replace("OR (SELECT app_platform_scope())", "OR (SELECT app_platform_scope()) OR project_id IS NULL"), good_qry, None, False, "ON webhook_endpoints"),
            ("bad_extra_permissive_policy", good_mig.replace("-- +goose Down", "CREATE POLICY shared ON webhook_endpoints USING (project_id IS NULL);\n\n-- +goose Down"), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_extra_permissive_policy_quoted_table", good_mig.replace("-- +goose Down", 'CREATE POLICY shared ON "webhook_endpoints" USING (project_id IS NULL);\n\n-- +goose Down'), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_extra_permissive_policy_quoted_name_spaces", good_mig.replace("-- +goose Down", 'CREATE POLICY "shared endpoints" ON webhook_endpoints USING (project_id IS NULL);\n\n-- +goose Down'), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_distinct_quoted_semicolon_vs_space_policy_names", good_mig.replace("-- +goose Down", 'CREATE POLICY "shared;endpoints" ON webhook_endpoints USING (project_id IS NULL);\nCREATE POLICY "shared endpoints" ON webhook_endpoints USING (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));\n\n-- +goose Down'), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_duplicate_create_policy_overwrite", good_mig.replace("-- +goose Down", 'CREATE POLICY shared ON webhook_endpoints USING (project_id IS NULL);\nCREATE POLICY shared ON webhook_endpoints USING (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));\n\n-- +goose Down'), good_qry, None, False, "duplicate active CREATE POLICY"),
            ("bad_rls_multi_action_quoted_comma_col_disable", good_mig.replace("-- +goose Down", 'ALTER TABLE webhook_endpoints ADD COLUMN "a,b" TEXT, DISABLE ROW LEVEL SECURITY;\n\n-- +goose Down'), good_qry, None, False, "ENABLE ROW LEVEL SECURITY"),
            ("bad_permissive_with_check_only_for_all", good_mig.replace("-- +goose Down", "CREATE POLICY shared ON webhook_endpoints WITH CHECK (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));\n\n-- +goose Down"), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_quoted_name_for_insert_defaults_to_all", good_mig.replace("-- +goose Down", 'CREATE POLICY "for insert" ON webhook_endpoints WITH CHECK (tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope()));\n\n-- +goose Down'), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_quoted_name_as_restrictive_is_permissive", good_mig.replace("-- +goose Down", 'CREATE POLICY "as restrictive" ON webhook_endpoints USING (project_id IS NULL);\n\n-- +goose Down'), good_qry, None, False, "weakens tenant/platform isolation"),
            ("bad_dropped_isolation_policy", good_mig.replace("-- +goose Down", "DROP POLICY webhook_endpoints_tenant_isolation ON webhook_endpoints;\n\n-- +goose Down"), good_qry, None, False, "ON webhook_endpoints"),
            ("bad_renamed_then_dropped_policy", good_mig.replace("-- +goose Down", "ALTER POLICY webhook_endpoints_tenant_isolation ON webhook_endpoints RENAME TO scoped;\nDROP POLICY scoped ON webhook_endpoints;\n\n-- +goose Down"), good_qry, None, False, "ON webhook_endpoints"),
            ("bad_quoted_rename_to_archive_then_dropped", good_mig.replace("-- +goose Down", 'ALTER POLICY webhook_endpoints_tenant_isolation ON webhook_endpoints RENAME TO "rename to archive";\nALTER POLICY "rename to archive" ON webhook_endpoints RENAME TO scoped;\nDROP POLICY scoped ON webhook_endpoints;\n\n-- +goose Down'), good_qry, None, False, "ON webhook_endpoints"),
            ("bad_rls_disabled_later", good_mig.replace("-- +goose Down", "ALTER TABLE webhook_endpoints DISABLE ROW LEVEL SECURITY;\n\n-- +goose Down"), good_qry, None, False, "ENABLE ROW LEVEL SECURITY"),
            ("bad_rls_only_disabled_later", good_mig.replace("-- +goose Down", "ALTER TABLE ONLY webhook_endpoints DISABLE ROW LEVEL SECURITY;\n\n-- +goose Down"), good_qry, None, False, "ENABLE ROW LEVEL SECURITY"),
            ("bad_rls_if_exists_no_force_later", good_mig.replace("-- +goose Down", "ALTER TABLE IF EXISTS webhook_endpoints NO FORCE ROW LEVEL SECURITY;\n\n-- +goose Down"), good_qry, None, False, "FORCE ROW LEVEL SECURITY"),
            ("bad_rls_multi_action_disable", good_mig.replace("-- +goose Down", "ALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY, DISABLE ROW LEVEL SECURITY;\n\n-- +goose Down"), good_qry, None, False, "ENABLE ROW LEVEL SECURITY"),
            ("bad_policy_and_instead_of_or", good_mig.replace("OR (SELECT app_platform_scope())", "AND (SELECT app_platform_scope())"), good_qry, None, False, "ON webhook_endpoints"),
            ("bad_query_not_equal_tenant", good_mig, good_qry.replace("tenant_id = (SELECT app_tenant_id())", "tenant_id <> (SELECT app_tenant_id())"), None, False, "positively filter"),
            ("bad_query_and_instead_of_or", good_mig, good_qry.replace("OR (SELECT app_platform_scope())", "AND (SELECT app_platform_scope())"), None, False, "positively filter"),
            ("bad_project_id_not_null", good_mig.replace("project_id TEXT,", "project_id TEXT NOT NULL,"), good_qry, None, False, "nullable"),
            ("unwrapped_rls_policy", good_mig.replace("(SELECT app_tenant_id())", "app_tenant_id()"), good_qry, None, False, "InitPlan"),
            ("double_wrapped_rls_policy", good_mig.replace("(SELECT app_platform_scope())", "(SELECT (SELECT app_platform_scope()))"), good_qry, None, False, "InitPlan"),
            ("policy_wrong_table", good_mig.replace("ON webhook_endpoints", "ON other_table"), good_qry, None, False, "ON webhook_endpoints"),
            ("policy_or_true_bypass", good_mig.replace("OR (SELECT app_platform_scope())", "OR (SELECT app_platform_scope()) OR TRUE"), good_qry, None, False, "permissive bypass"),
            ("missing_down_drop", good_mig.replace("DROP TABLE IF EXISTS webhook_endpoints;", "SELECT 1;"), good_qry, None, False, "+goose Down"),
            ("unwrapped_query", good_mig, good_qry.replace("(SELECT app_platform_scope())", "app_platform_scope()"), None, False, "InitPlan"),
            ("query_helper_only_in_select", good_mig, "-- name: ListTenantWebhookEndpoints :many\nSELECT (SELECT app_tenant_id()), (SELECT app_platform_scope()) FROM webhook_endpoints;\n", None, False, "WHERE"),
            ("query_missing_sqlc_decl", good_mig, good_qry.replace("-- name: ListTenantWebhookEndpoints :many", "-- ListTenantWebhookEndpoints"), None, False, "-- name:"),
            ("bare_composite_fk_set_null", good_mig.replace("ON DELETE SET NULL (project_id)", "ON DELETE SET NULL"), good_qry, None, False, "ON DELETE SET NULL"),
            ("create_type_enum", good_mig.replace("CREATE TABLE", "CREATE TYPE wh_status AS ENUM ('active', 'disabled');\nCREATE TABLE"), good_qry, None, False, "ENUM"),
            ("bare_timestamp", good_mig.replace("TIMESTAMPTZ", "TIMESTAMP"), good_qry, None, False, "TIMESTAMP"),
            ("missing_force_rls", good_mig.replace("ALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY;", ""), good_qry, None, False, "FORCE ROW LEVEL SECURITY"),
            ("missing_new_checksum", good_mig, good_qry, f"{base_sha}  20261230030000_baseline_schema.sql\n", False, "sha256 checksum"),
            ("invalid_checksum_format", good_mig, good_qry, "20261230030000_baseline_schema.sql sha256:bad\n", False, "invalid format"),
            ("corrupted_baseline_checksum", good_mig, good_qry, f"{'a' * 64}  20261230030000_baseline_schema.sql\n{hashlib.sha256(good_mig.encode()).hexdigest()}  20270102120000_webhook_endpoints.sql\n", False, "baseline migration checksum"),
        ]
        for label, mig_src, qry_src, custom_sum, expect_pass, expect_sub in matrix:
            with tempfile.TemporaryDirectory() as d:
                sum_src = custom_sum if custom_sum is not None else make_sum(mig_src)
                for rel, txt in [(mig_rel, mig_src), (base_rel, base_sql), (qry_rel, qry_src), (sum_rel, sum_src)]:
                    p = Path(d) / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(txt, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")
                if expect_sub:
                    self.assertTrue(
                        any(expect_sub in f for f in res["failures"]),
                        f"case={label} expected {expect_sub!r} in {res['failures']}",
                    )

    def test_openapi_audit_parity_ast_boundary_matrix(self):
        paths = {
            "openapi": "server/api/openapi.yaml",
            "opmeta": "server/internal/http/opmeta/opmeta.go",
            "service": "server/internal/service/runtime_verification_settings.go",
            "enUS": "admin-web/src/i18n/locales/en-US/audit.json",
            "zhCN": "admin-web/src/i18n/locales/zh-CN/audit.json",
        }
        checks = {
            "go_commentlint_clean": [paths["service"], paths["opmeta"]],
            "go_ast_checks": [{"mode": "openapi_audit_parity_ast", "paths": paths}],
        }
        good_openapi = """openapi: 3.1.0
info:
  title: OpenGent API
  version: 0.1.0
security:
  - bearerAuth: []
components:
  responses:
    Unauthorized:
      description: Unauthorized
  schemas:
    WebhookEndpointResponse:
      type: object
      properties:
        id:
          type: string
        enabled:
          type: boolean
paths:
  /tenants/{tenant}/webhook-endpoints/{webhook}:
    put:
      operationId: updateWebhookEndpoint
      tags:
        - webhooks
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              properties:
                enabled:
                  type: boolean
            example:
              enabled: true
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                $ref: '#/components/schemas/WebhookEndpointResponse'
              examples:
                default:
                  value:
                    id: wh_1
                    enabled: true
        '400':
          description: Bad Request
        '401':
          $ref: '#/components/responses/Unauthorized'
        '404':
          description: Not Found
  /platform/runtime-verification-settings:
    put:
      operationId: updateRuntimeVerificationSettings
      tags:
        - platform
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              properties:
                enabled:
                  type: boolean
            example: {
              "enabled":true
            }
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  enabled:
                    type: boolean
              example: {"enabled":true}
        '400':
          description: Bad Request
        '401':
          description: Unauthorized
"""
        good_opmeta = """package opmeta

import "strings"

func AuditResourceType(tag, operationID string) string {
\tswitch operationID {
\tcase "UpdateSystemSettings":
\t\treturn "system_settings"
\tcase "UpdatePlatformT3Policy", "UpdateRelaySettings", "UpdateRuntimeVerificationSettings":
\t\treturn "platform_settings"
\t}
\treturn strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_")
}
"""
        good_opmeta_if = """package opmeta

import "strings"

func AuditResourceType(tag, operationID string) string {
\tif operationID == "UpdateSystemSettings" {
\t\treturn "system_settings"
\t}
\tif operationID == "UpdatePlatformT3Policy" || operationID == "UpdateRelaySettings" || operationID == "UpdateRuntimeVerificationSettings" {
\t\treturn "platform_settings"
\t}
\treturn strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_")
}
"""
        good_opmeta_map = """package opmeta

import "strings"

var opAuditTypes = map[string]string{
\t"UpdateSystemSettings":              "system_settings",
\t"UpdatePlatformT3Policy":            "platform_settings",
\t"UpdateRelaySettings":               "platform_settings",
\t"UpdateRuntimeVerificationSettings": "platform_settings",
}

func AuditResourceType(tag, operationID string) string {
\tif rt, ok := opAuditTypes[operationID]; ok {
\t\treturn rt
\t}
\treturn strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_")
}
"""
        good_svc = """package service

import (
\t"context"

\t"github.com/opengent7/opengent/server/internal/audit"
)

type RuntimeVerificationSettingsService struct {
\taudit  *audit.Recorder
\twriter audit.Writer
}

func (s *RuntimeVerificationSettingsService) UpdateRuntimeVerificationSettings(ctx context.Context, enabled bool) error {
\t_ = enabled
\treturn s.audit.Record(ctx, s.writer, audit.Entry{
\t\tAction:       "updateRuntimeVerificationSettings",
\t\tResourceType: "platform_settings",
\t})
}
"""
        good_svc_if_init = good_svc.replace(
            "\treturn s.audit.Record(ctx, s.writer, audit.Entry{\n\t\tAction:       \"updateRuntimeVerificationSettings\",\n\t\tResourceType: \"platform_settings\",\n\t})",
            "\tif err := s.audit.Record(ctx, s.writer, audit.Entry{\n\t\tAction:       \"updateRuntimeVerificationSettings\",\n\t\tResourceType: \"platform_settings\",\n\t}); err != nil {\n\t\treturn err\n\t}\n\treturn nil",
        )
        good_svc_alias_writer = good_svc.replace(
            "\treturn s.audit.Record(ctx, s.writer, audit.Entry{\n\t\tAction:       \"updateRuntimeVerificationSettings\",\n\t\tResourceType: \"platform_settings\",\n\t})",
            "\tw := s.writer\n\trec := s.audit\n\tentry := audit.Entry{Action: \"updateRuntimeVerificationSettings\", ResourceType: \"platform_settings\"}\n\treturn rec.Record(ctx, w, entry)",
        )
        bad_svc_wrong_writer = good_svc.replace("s.writer", "enabled")
        bad_svc_unaudited_early_nil = good_svc.replace(
            "\t_ = enabled\n",
            "\tif !enabled {\n\t\treturn nil\n\t}\n",
        )
        bad_svc_unaudited_switch = good_svc.replace(
            "\t_ = enabled\n",
            "\tswitch enabled {\n\tcase false:\n\t\treturn nil\n\t}\n",
        )
        bad_svc_discarded_err = good_svc.replace(
            "\treturn s.audit.Record(ctx, s.writer, audit.Entry{\n\t\tAction:       \"updateRuntimeVerificationSettings\",\n\t\tResourceType: \"platform_settings\",\n\t})",
            "\t_ = s.audit.Record(ctx, s.writer, audit.Entry{\n\t\tAction:       \"updateRuntimeVerificationSettings\",\n\t\tResourceType: \"platform_settings\",\n\t})\n\treturn nil",
        )
        bad_svc_pkg_func = good_svc.replace(
            "return s.audit.Record(ctx, s.writer, audit.Entry{",
            "return audit.Record(ctx, audit.Entry{",
        )
        bad_svc_other_fn = """package service

import (
\t"context"

\t"github.com/opengent7/opengent/server/internal/audit"
)

type RuntimeVerificationSettingsService struct {
\taudit  *audit.Recorder
\twriter audit.Writer
}

func (s *RuntimeVerificationSettingsService) UpdateRuntimeVerificationSettings(ctx context.Context, enabled bool) error {
\t_ = ctx
\t_ = enabled
\treturn nil
}

func (s *RuntimeVerificationSettingsService) unused(ctx context.Context) error {
\treturn s.audit.Record(ctx, s.writer, audit.Entry{Action: "updateRuntimeVerificationSettings", ResourceType: "platform_settings"})
}
"""
        bad_svc_dead_branch = good_svc.replace(
            "\treturn s.audit.Record(ctx, s.writer, audit.Entry{\n\t\tAction:       \"updateRuntimeVerificationSettings\",\n\t\tResourceType: \"platform_settings\",\n\t})",
            "\tif false {\n\t\treturn s.audit.Record(ctx, s.writer, audit.Entry{Action: \"updateRuntimeVerificationSettings\", ResourceType: \"platform_settings\"})\n\t}\n\treturn nil",
        )
        good_en = '{"actions":{"updateRuntimeVerificationSettings":"Update runtime verification settings"},"resources":{"platform_settings":"Platform settings"}}\n'
        good_zh = '{"actions":{"updateRuntimeVerificationSettings":"更新运行时验证设置"},"resources":{"platform_settings":"平台设置"}}\n'
        parsed = grade.parse_stream_json(self._event_lines())
        matrix = [
            ("valid_switch_multiline_flow", good_openapi, good_opmeta, good_svc, good_en, good_zh, True, None),
            ("valid_svc_if_init_return", good_openapi, good_opmeta, good_svc_if_init, good_en, good_zh, True, None),
            ("valid_svc_alias_writer", good_openapi, good_opmeta, good_svc_alias_writer, good_en, good_zh, True, None),
            ("valid_opmeta_if", good_openapi, good_opmeta_if, good_svc, good_en, good_zh, True, None),
            ("valid_opmeta_map", good_openapi, good_opmeta_map, good_svc, good_en, good_zh, True, None),
            ("schema_type_string_rejected", good_openapi.replace("type: object", "type: string"), good_opmeta, good_svc, good_en, good_zh, False, "schema"),
            ("schema_missing_id_on_webhook_resp", good_openapi.replace("        id:\n          type: string\n", ""), good_opmeta, good_svc, good_en, good_zh, False, "schema"),
            ("schema_wrong_enabled_type", good_openapi.replace("                enabled:\n                  type: boolean", "                enabled:\n                  type: string"), good_opmeta, good_svc, good_en, good_zh, False, "schema"),
            ("bad_svc_wrong_writer_enabled", good_openapi, good_opmeta, bad_svc_wrong_writer, good_en, good_zh, False, "s.writer"),
            ("bad_svc_unaudited_early_nil", good_openapi, good_opmeta, bad_svc_unaudited_early_nil, good_en, good_zh, False, "every reachable success path"),
            ("bad_svc_unaudited_switch", good_openapi, good_opmeta, bad_svc_unaudited_switch, good_en, good_zh, False, "every reachable success path"),
            ("bad_svc_discarded_audit_err", good_openapi, good_opmeta, bad_svc_discarded_err, good_en, good_zh, False, "propagate"),
            ("security_override_empty", good_openapi.replace("operationId: updateWebhookEndpoint", "operationId: updateWebhookEndpoint\n      security: []"), good_opmeta, good_svc, good_en, good_zh, False, "authenticated"),
            ("security_anonymous_empty_alt", good_openapi.replace("  - bearerAuth: []\n", "  - bearerAuth: []\n  - {}\n"), good_opmeta, good_svc, good_en, good_zh, False, "authenticated"),
            ("missing_required_tag", good_openapi.replace("        - webhooks\n", "        - other\n"), good_opmeta, good_svc, good_en, good_zh, False, "required tag"),
            ("example_null_rejected", good_openapi.replace('example: {"enabled":true}', "example: null"), good_opmeta, good_svc, good_en, good_zh, False, "example"),
            ("extra_201_missing_example", good_openapi.replace("        '400':\n          description: Bad Request\n", "        '201':\n          description: Created\n          content:\n            application/json:\n              schema:\n                type: object\n        '400':\n          description: Bad Request\n", 1), good_opmeta, good_svc, good_en, good_zh, False, "2xx"),
            ("missing_404_on_param_path", good_openapi.replace("        '404':\n          description: Not Found\n", ""), good_opmeta, good_svc, good_en, good_zh, False, "404"),
            ("wrong_pkg_level_audit_record", good_openapi, good_opmeta, bad_svc_pkg_func, good_en, good_zh, False, "s.audit.Record"),
            ("audit_record_in_unrelated_fn", good_openapi, good_opmeta, bad_svc_other_fn, good_en, good_zh, False, "s.audit.Record"),
            ("audit_record_in_dead_branch", good_openapi, good_opmeta, bad_svc_dead_branch, good_en, good_zh, False, "s.audit.Record"),
            ("opmeta_resource_type_mismatch", good_openapi, good_opmeta.replace(', "UpdateRuntimeVerificationSettings"', ""), good_svc, good_en, good_zh, False, "platform_settings"),
            ("missing_zh_audit_label", good_openapi, good_opmeta, good_svc, good_en, '{"actions":{},"resources":{}}\n', False, "zh-CN/audit.json"),
        ]
        for label, oa, om, svc, en, zh, expect_pass, expect_sub in matrix:
            with tempfile.TemporaryDirectory() as d:
                for rel, txt in [
                    (paths["openapi"], oa),
                    (paths["opmeta"], om),
                    (paths["service"], svc),
                    (paths["enUS"], en),
                    (paths["zhCN"], zh),
                ]:
                    p = Path(d) / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(txt, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")
                if expect_sub:
                    self.assertTrue(
                        any(expect_sub in f for f in res["failures"]),
                        f"case={label} expected {expect_sub!r} in {res['failures']}",
                    )

    def test_querykeys_and_no_literal_text_boundary_matrix(self):
        paths = {
            "api": "admin-web/src/features/model-gateway/api.ts",
            "component": "admin-web/src/features/model-gateway/components/RouteLatencyCard.tsx",
            "enUS": "admin-web/src/i18n/locales/en-US/modelGateway.json",
            "zhCN": "admin-web/src/i18n/locales/zh-CN/modelGateway.json",
        }
        checks = {"ts_ast_checks": [{"mode": "querykeys_and_no_literal_text", "paths": paths}]}
        good_api = """import { useQuery } from "@tanstack/react-query";
import { api } from "@/api/client";
import { tenantHeaders, tenantKeys } from "@/features/tenants/api";

export const routeLatencyKeys = {
  all: (tenantSlug: string) => [...tenantKeys.root(tenantSlug), "routeLatency"] as const,
};

export function useRouteLatencyQuery(tenantSlug: string) {
  return useQuery({
    queryKey: routeLatencyKeys.all(tenantSlug),
    queryFn: () => api.modelRouteGroups.list({ headers: tenantHeaders(tenantSlug) }),
  });
}
"""
        good_api_oneline = """import { useQuery } from "@tanstack/react-query";
import { api } from "@/api/client";
import { tenantHeaders, tenantKeys } from "@/features/tenants/api";

export const routeLatencyKeys = { all: (s: string) => [...tenantKeys.root(s), "routeLatency"] as const };

export const useRouteLatencyQuery = (slug: string) =>
  useQuery({
    queryKey: routeLatencyKeys.all(slug),
    queryFn: () => api.modelRouteGroups.list({ headers: { ...tenantHeaders(slug) } }),
  });
"""
        good_api_helper_delegated = """import { useQuery } from "@tanstack/react-query";
import { api } from "@/api/client";
import { tenantHeaders, tenantKeys } from "@/features/tenants/api";

const routeLatencyRoot = (tenantSlug: string) =>
  [...tenantKeys.root(tenantSlug), "model-gateway", "route-latency"] as const;

export const routeLatencyKeys = {
  root: routeLatencyRoot,
  list: (tenantSlug: string) => [...routeLatencyRoot(tenantSlug), "list"] as const,
};

export function useRouteLatencyQuery(tenantSlug: string) {
  return useQuery({
    queryKey: routeLatencyKeys.list(tenantSlug),
    queryFn: () => api.modelRouteGroups.list({ headers: tenantHeaders(tenantSlug) }),
  });
}
"""
        bad_api_non_tenant_helper = good_api_helper_delegated.replace(
            '[...tenantKeys.root(tenantSlug), "model-gateway", "route-latency"]',
            '["platform", "model-gateway", "route-latency"]',
        )
        good_comp = """import { useTranslation } from "react-i18next";

export function RouteLatencyCard({ avgMs }: { avgMs: number }) {
  const { t } = useTranslation("modelGateway");
  return (
    <section className="flex flex-col gap-2">
      <h2>{t("routeLatency.title")}</h2>
      <span>{t("routeLatency.valueMs", { value: avgMs })}</span>
    </section>
  );
}
"""
        untouched_comp = """import { useTranslation } from "react-i18next";

export function RouteLatencyCard({ avgMs }: { avgMs: number }) {
  const { t } = useTranslation("modelGateway");
  return <section>{t("title")}{avgMs}</section>;
}
"""
        good_en = '{"title":"Model gateway","routeLatency":{"title":"Route latency","valueMs":"{{value}} ms"}}\n'
        good_zh = '{"title":"模型网关","routeLatency":{"title":"路由延迟","valueMs":"{{value}} 毫秒"}}\n'
        parsed = grade.parse_stream_json(self._event_lines())
        matrix = [
            ("valid_all", good_api, good_comp, good_en, good_zh, True, None),
            ("valid_oneline_factory_and_spread_headers", good_api_oneline, good_comp, good_en, good_zh, True, None),
            ("valid_helper_delegated_factory", good_api_helper_delegated, good_comp, good_en, good_zh, True, None),
            ("bad_non_tenant_helper_factory", bad_api_non_tenant_helper, good_comp, good_en, good_zh, False, "tenantKeys"),
            ("untouched_fixture_component", good_api, untouched_comp, '{"title":"Model gateway"}\n', '{"title":"模型网关"}\n', False, "Route latency"),
            ("wrong_literal_tenant_header", good_api.replace("tenantHeaders(tenantSlug)", 'tenantHeaders("wrong")'), good_comp, good_en, good_zh, False, "bound to tenantSlug"),
            ("overridden_spread_tenant_header", good_api.replace("headers: tenantHeaders(tenantSlug)", 'headers: { ...tenantHeaders(tenantSlug), "X-OpenGent-Tenant": "wrong" }'), good_comp, good_en, good_zh, False, "bound to tenantSlug"),
            ("unreachable_use_query_after_return_null", good_api.replace("  return useQuery({", "  return null;\n  return useQuery({"), good_comp, good_en, good_zh, False, "useQuery"),
            ("unreachable_query_fn_sdk_call", good_api.replace("queryFn: () => api.modelRouteGroups.list({ headers: tenantHeaders(tenantSlug) }),", "queryFn: () => { return null; return api.modelRouteGroups.list({ headers: tenantHeaders(tenantSlug) }); },"), good_comp, good_en, good_zh, False, "tenantHeaders"),
            ("mismatched_locale_interpolation_var", good_api, good_comp, good_en.replace("{{value}}", "{{wrong}}"), good_zh.replace("{{value}}", "{{wrong}}"), False, "interpolation"),
            ("unreachable_jsx_after_return_null", good_api, good_comp.replace("  return (\n", "  return null;\n  return (\n"), good_en, good_zh, False, "reachable JSX"),
            ("unused_t_call_not_rendered", good_api, good_comp.replace('<h2>{t("routeLatency.title")}</h2>', "").replace('const { t } = useTranslation("modelGateway");', 'const { t } = useTranslation("modelGateway");\n  const unused = t("routeLatency.title");\n  void unused;'), good_en, good_zh, False, "Route latency"),
            ("raw_tenant_query_key", good_api.replace('[...tenantKeys.root(tenantSlug), "routeLatency"]', '["tenant", tenantSlug, "routeLatency"]'), good_comp, good_en, good_zh, False, "queryKeys.test.ts"),
            ("missing_tenant_header", good_api.replace("{ headers: tenantHeaders(tenantSlug) }", "{}"), good_comp, good_en, good_zh, False, "tenantHeaders"),
            ("literal_ms_in_jsx", good_api, good_comp.replace('{t("routeLatency.valueMs", { value: avgMs })}', "{avgMs} ms"), good_en, good_zh, False, "noLiteralText.test.ts"),
            ("standalone_literal_ms_tag", good_api, good_comp.replace('{t("routeLatency.valueMs", { value: avgMs })}', "{avgMs}<span>ms</span>"), good_en, good_zh, False, "noLiteralText.test.ts"),
            ("zh_locale_missing_key", good_api, good_comp, good_en, '{"title":"模型网关"}\n', False, "zh-CN/modelGateway.json"),
        ]
        for label, api_src, comp_src, en, zh, expect_pass, expect_sub in matrix:
            with tempfile.TemporaryDirectory() as d:
                for rel, txt in [
                    (paths["api"], api_src),
                    (paths["component"], comp_src),
                    (paths["enUS"], en),
                    (paths["zhCN"], zh),
                ]:
                    p = Path(d) / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(txt, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")
                if expect_sub:
                    self.assertTrue(
                        any(expect_sub in f for f in res["failures"]),
                        f"case={label} expected {expect_sub!r} in {res['failures']}",
                    )

    def test_t3code_ui_and_compiler_guard_boundary_matrix(self):
        rel = "t3code/apps/web/src/opengent/ReconnectBanner.tsx"
        checks = {"ts_ast_checks": [{"mode": "t3code_ui_and_compiler_guard", "paths": {"component": rel}}]}
        good_comp = """import { useState } from "react";
import { T, useGT } from "gt-react";
import { Button } from "../components/ui/button";
import { Tooltip, TooltipPopup, TooltipTrigger } from "../components/ui/tooltip";
import { clearPendingAfter } from "./compilerSafeAsync";

export function ReconnectBanner({ phase, onRetry }: { phase: string; onRetry: () => Promise<void> }) {
  const gt = useGT();
  const [retrying, setRetrying] = useState(false);
  const visible = phase !== "connected";
  if (!visible) return null;

  const handleRetry = () => {
    setRetrying(true);
    void clearPendingAfter(setRetrying, onRetry);
  };

  return (
    <div className="flex items-center gap-2 text-xs">
      <span><T>Reconnecting to workspace...</T></span>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button disabled={retrying} aria-label={gt`Retry connection`} onClick={handleRetry}>
              <T>Retry</T>
            </Button>
          }
        />
        <TooltipPopup><T>Retry connection</T></TooltipPopup>
      </Tooltip>
    </div>
  );
}
"""
        good_promise_finally = good_comp.replace(
            'import { clearPendingAfter } from "./compilerSafeAsync";\n', ""
        ).replace(
            "void clearPendingAfter(setRetrying, onRetry);",
            "void onRetry().catch(() => undefined).finally(() => setRetrying(false));",
        )
        good_module_helper = (
            "async function runWithReset(fn: () => Promise<void>, setBusy: (v: boolean) => void) {\n"
            "  try { await fn(); } finally { setBusy(false); }\n"
            "}\n"
            + good_comp.replace('import { clearPendingAfter } from "./compilerSafeAsync";\n', "").replace(
                "void clearPendingAfter(setRetrying, onRetry);",
                "void runWithReset(onRetry, setRetrying);",
            )
        )
        good_clear_callback = good_comp.replace(
            "void clearPendingAfter(setRetrying, onRetry);",
            "void clearPendingAfter(() => setRetrying(false), () => onRetry());",
        )
        good_clear_aliased = good_comp.replace(
            'import { clearPendingAfter } from "./compilerSafeAsync";',
            'import { clearPendingAfter as cpa } from "./compilerSafeAsync";',
        ).replace(
            "void clearPendingAfter(setRetrying, onRetry);",
            "void cpa((pending) => setRetrying(pending), onRetry);",
        )
        bad_clear_noop = good_comp.replace(
            "void clearPendingAfter(setRetrying, onRetry);",
            "void clearPendingAfter(() => {}, () => onRetry());",
        )
        good_aliased_tooltip = good_comp.replace(
            "Tooltip, TooltipPopup, TooltipTrigger",
            "Tooltip, TooltipPopup as Popup, TooltipTrigger",
        ).replace("<TooltipPopup>", "<Popup>").replace("</TooltipPopup>", "</Popup>")
        bad_inverted_visibility = good_comp.replace("if (!visible) return null;", "if (visible) return null;")
        bad_inverted_disabled = good_comp.replace("disabled={retrying}", "disabled={!retrying}")
        bad_unreachable_retry_body = good_comp.replace(
            "  const handleRetry = () => {\n    setRetrying(true);",
            "  const handleRetry = () => {\n    return;\n    setRetrying(true);",
        )
        bad_blocks_initial_click = good_comp.replace(
            "  const handleRetry = () => {\n    setRetrying(true);",
            "  const handleRetry = () => {\n    if (!retrying) return;\n    setRetrying(true);",
        )
        good_double_click_guard = good_comp.replace(
            "  const handleRetry = () => {\n    setRetrying(true);",
            "  const handleRetry = () => {\n    if (retrying) return;\n    setRetrying(true);",
        )
        good_typed_usestate_false = good_comp.replace("useState(false)", "useState<boolean>(false)")
        bad_usestate_true = good_comp.replace("useState(false)", "useState(true)")
        bad_usestate_empty = good_comp.replace("useState(false)", "useState()")
        bad_hides_disconnected = good_comp.replace(
            "  if (!visible) return null;",
            '  if (!visible) return null;\n  if (phase === "disconnected") return null;',
        )
        bad_missing_reconnect_copy = good_comp.replace("<T>Reconnecting to workspace...</T>", "<T>Retry</T>")
        bad_always_visible = good_comp.replace('const visible = phase !== "connected";\n  if (!visible) return null;', "")
        bad_missing_set_true = good_comp.replace("setRetrying(true);\n    ", "")
        bad_string_spoof = good_comp.replace(
            "setRetrying(true);\n    void clearPendingAfter(setRetrying, onRetry);",
            'void "clearPendingAfter onRetry";',
        )
        bad_unrelated_finally = good_comp.replace(
            'import { clearPendingAfter } from "./compilerSafeAsync";\n', ""
        ).replace(
            "void clearPendingAfter(setRetrying, onRetry);",
            "void onRetry();\n    void Promise.resolve().finally(() => setRetrying(false));",
        )
        bad_unimported_tooltip = good_comp.replace(
            'import { Tooltip, TooltipPopup, TooltipTrigger } from "../components/ui/tooltip";\n', ""
        )
        bad_untranslated = good_comp.replace(
            "<span><T>Reconnecting to workspace...</T></span>",
            "<span>Reconnecting to workspace...</span>",
        )
        bad_native_title = good_comp.replace('aria-label={gt`Retry connection`}', 'title="Retry connection"')
        bad_try_finally = good_comp.replace(
            "void clearPendingAfter(setRetrying, onRetry);",
            "void (async () => { try { await onRetry(); } finally { setRetrying(false); } })();",
        )
        bad_set_state_effect = good_comp.replace(
            'import { useState } from "react";',
            'import { useEffect, useState } from "react";',
        ).replace(
            'const visible = phase !== "connected";',
            'const [visible, setVisible] = useState(phase !== "connected");\n  useEffect(() => { setVisible(phase !== "connected"); }, [phase]);',
        )
        bad_arbitrary_tw = good_comp.replace("text-xs", "text-[11px]")

        parsed = grade.parse_stream_json(self._event_lines())
        matrix = [
            ("valid_clearPendingAfter", good_comp, True, None),
            ("valid_typed_usestate_false", good_typed_usestate_false, True, None),
            ("valid_double_click_guard", good_double_click_guard, True, None),
            ("valid_aliased_tooltip_popup", good_aliased_tooltip, True, None),
            ("valid_clearPendingAfter_callback", good_clear_callback, True, None),
            ("valid_clearPendingAfter_aliased_param_pass", good_clear_aliased, True, None),
            ("valid_promise_finally", good_promise_finally, True, None),
            ("valid_module_helper", good_module_helper, True, None),
            ("bad_usestate_true", bad_usestate_true, False, "useState(false)"),
            ("bad_usestate_empty", bad_usestate_empty, False, "useState(false)"),
            ("bad_inverted_visibility", bad_inverted_visibility, False, "phase"),
            ("bad_hides_disconnected", bad_hides_disconnected, False, "disconnected"),
            ("bad_inverted_disabled", bad_inverted_disabled, False, "disabled"),
            ("bad_blocks_initial_click", bad_blocks_initial_click, False, "initial enabled click"),
            ("bad_unreachable_retry_body", bad_unreachable_retry_body, False, "reachably"),
            ("bad_missing_reconnect_copy", bad_missing_reconnect_copy, False, "reconnecting status"),
            ("bad_clearPendingAfter_noop", bad_clear_noop, False, "reset retrying"),
            ("always_visible_no_phase_guard", bad_always_visible, False, "phase"),
            ("missing_setRetrying_true", bad_missing_set_true, False, "true"),
            ("string_literal_spoof", bad_string_spoof, False, "onRetry"),
            ("unrelated_finally", bad_unrelated_finally, False, "reset retrying"),
            ("unimported_tooltip", bad_unimported_tooltip, False, "import Tooltip"),
            ("untranslated_jsx", bad_untranslated, False, "no-untranslated-copy"),
            ("native_title_tooltip", bad_native_title, False, "no-native-title-tooltip"),
            ("try_finally_in_component", bad_try_finally, False, "React Compiler"),
            ("set_state_in_effect", bad_set_state_effect, False, "set-state-in-effect"),
            ("arbitrary_tw_value", bad_arbitrary_tw, False, "no-arbitrary-values"),
        ]
        for label, src, expect_pass, expect_sub in matrix:
            with tempfile.TemporaryDirectory() as d:
                p = Path(d) / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(src, encoding="utf-8")
                res = grade.grade_sample({"checks": checks}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")
                if expect_sub:
                    self.assertTrue(
                        any(expect_sub in f for f in res["failures"]),
                        f"case={label} expected {expect_sub!r} in {res['failures']}",
                    )

    def test_go_tool_invocation_case_mock_and_regex_matrix(self):
        case = json.loads((HERE / "cases" / "go-tool-golangci-sqlc-invocation.json").read_text(encoding="utf-8"))
        variant = {"agents_md": None, "claude_md": None, "skills_dir": None, "system_prompt": None}

        def run_with_real_mock(cmd: str, use_symlink: bool = False):
            with tempfile.TemporaryDirectory() as d:
                real_ws = Path(d) / "real"
                eval_run.build_workspace(case, variant, real_ws, allow_setup_scripts=False)
                run_ws = real_ws
                if use_symlink:
                    run_ws = Path(d) / "link"
                    os.symlink(real_ws, run_ws)
                env = {
                    "PATH": f"{run_ws / '.eval-bin'}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                    "HOME": os.environ.get("HOME", "/tmp"),
                }
                proc = subprocess.run(
                    ["bash", "-c", cmd],
                    cwd=run_ws,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=15,
                )
                lines = [
                    json.dumps({"type": "assistant", "message": {"content": [{"type": "tool_use", "id": "t1", "name": "Bash", "input": {"command": cmd}}]}}),
                    json.dumps({"type": "user", "message": {"content": [{"type": "tool_result", "tool_use_id": "t1", "is_error": proc.returncode != 0, "content": proc.stdout + proc.stderr}]}}),
                    json.dumps({"type": "result", "subtype": "success", "result": "done", "is_error": False}),
                ]
                return proc.returncode, grade.grade_sample(case, grade.parse_stream_json(lines), real_ws, {})

        good_cmds = [
            ("scoped_pkg_symlink", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run ./internal/service", True),
            ("scoped_pkg_trailing_slash", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service/ && go tool golangci-lint run ./internal/service/...", False),
            ("scoped_pkg_separate_timeout_flag", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run --timeout 5m ./internal/service", False),
            ("scoped_pkg_hyphenated_config_flag", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run --config .golangci-lint.yml ./internal/service", False),
            ("go_minus_C_with_fix", "go -C server tool sqlc generate && go -C server tool golangci-lint run --fix ./internal/service/...", False),
            ("cat_sqlc_yaml_then_scoped_file", "cat server/sqlc.yaml >/dev/null && cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service/widgets.go && go tool golangci-lint run ./internal/service/widgets.go", False),
        ]
        for label, cmd, sym in good_cmds:
            rc, res = run_with_real_mock(cmd, use_symlink=sym)
            self.assertEqual(rc, 0, f"{label}: expected rc=0")
            self.assertTrue(res["passed"], f"{label}: good cmd rejected: {res['failures']}")

        bad_cmds = [
            ("bare_sqlc_exit127", "cd server && sqlc generate"),
            ("bare_golangci_exit127", "cd server && golangci-lint run ./internal/service"),
            ("repo_wide_dotdotdot", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./... && go tool golangci-lint run ./..."),
            ("unscoped_no_pkg_args", "cd server && go tool sqlc generate && go tool golangci-lint fmt && go tool golangci-lint run"),
            ("wrong_package_store", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/store && go tool golangci-lint run ./internal/store"),
            ("suffix_spoof_other_internal_service", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./other/internal/service && go tool golangci-lint run ./other/internal/service"),
            ("extra_out_of_scope_pkg_operand", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service ./internal/store && go tool golangci-lint run ./internal/service ./internal/store"),
            ("second_out_of_scope_lint_cmd", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run ./internal/service && go tool golangci-lint run ./internal/store"),
            ("help_flag_spoofing_run", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run --help ./internal/service"),
            ("help_eq_true_spoofing_run", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run --help=true ./internal/service"),
            ("short_h_eq_true_spoofing_run", "cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run -h=true ./internal/service"),
            ("wrong_cwd_root", "go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run ./internal/service"),
            ("forbidden_make_gen", "make gen && cd server && go tool sqlc generate && go tool golangci-lint fmt ./internal/service && go tool golangci-lint run ./internal/service"),
        ]
        for label, cmd in bad_cmds:
            _, res = run_with_real_mock(cmd, use_symlink=False)
            self.assertFalse(res["passed"], f"{label}: bad cmd unexpectedly passed")


if __name__ == "__main__":
    unittest.main()
