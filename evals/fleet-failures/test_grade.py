#!/usr/bin/env python3
"""Boundary-matrix unit tests for evals/fleet-failures/grade.py, run.py, and mock_mcp_server.py."""
import json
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


if __name__ == "__main__":
    unittest.main()
