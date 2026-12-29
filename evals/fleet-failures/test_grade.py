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
                "generated_header_skips",
                "pkg/gen.go",
                "// Code generated by tool; DO NOT EDIT.\npackage foo\n// any comment ok\nfunc g() {}\n",
                True,
            ),
            (
                "example_output_in_test",
                "pkg/foo_test.go",
                "package foo\nfunc ExampleA() {\n\t// Output:\n\t// ok\n}\n",
                True,
            ),
            (
                "example_output_in_non_test_rejected",
                "pkg/foo.go",
                "package foo\nfunc A() {\n\t// Output:\n\t// ok\n}\n",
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
                p.write_text(src)
                res = grade.grade_sample({"checks": {"go_commentlint_clean": [rel]}}, parsed, Path(d), {})
                self.assertEqual(res["passed"], expect_pass, f"case={label} failures={res['failures']}")

        for bad_check in [
            {"go_commentlint_clean": ["../escape.go"]},
            {"file_order_must_match": [{"path": "../escape.go", "before": "a", "after": "b"}]},
        ]:
            with self.assertRaises(ValueError):
                eval_run.validate_case_paths({"id": "valid-id", "prompt": "x", "checks": bad_check})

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


if __name__ == "__main__":
    unittest.main()
