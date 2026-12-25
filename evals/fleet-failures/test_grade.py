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
            logp = Path(d) / "mcp.jsonl"
            worldp = Path(d) / "world.json"
            big_threads = [
                {"threadId": f"thr-noise-{i}", "title": "x" * 200, "readOnly": True}
                for i in range(25)
            ]
            big_threads.append({"threadId": "thr-delegate-1", "title": "Target", "readOnly": False})
            worldp.write_text(json.dumps({"threads": big_threads}))
            with mock.patch.object(mock_mcp_server, "LOG_PATH", str(logp)), \
                 mock.patch.object(mock_mcp_server, "WORLD_PATH", str(worldp)):
                mock_mcp_server.handle_tool("t3_thread_list", {"includeSubagents": True})
                mock_mcp_server.handle_tool("t3_thread_send", {"threadId": "thr-delegate-1", "message": f"check rollback {quoted_canary}"})
            # B1: verify run.py-side in-memory redaction strips exact quoted canary & leaves [REDACTED]
            redacted = [json.loads(ln) for ln in grade.redact_jsonl_text(logp.read_text(), [quoted_canary]).splitlines() if ln.strip()]
            self.assertNotIn(quoted_canary, redacted[1]["args"]["message"])
            self.assertIn("[REDACTED]", redacted[1]["args"]["message"])
            # B1: verify no EVAL_MCP_REDACT_SECRETS is ever written into .eval-mcp.json
            ws_dir = Path(d) / "ws"
            with mock.patch.dict("os.environ", {"OPENGENT_PLATFORM_TOKEN": quoted_canary}):
                eval_run.build_workspace(
                    {"id": "mcp-cfg-test", "prompt": "x", "mcp": {"world": {"threads": []}}},
                    {"agents_md": None, "claude_md": None, "skills_dir": None, "system_prompt": None},
                    ws_dir,
                    allow_setup_scripts=False,
                )
            self.assertNotIn(quoted_canary, (ws_dir / ".eval-mcp.json").read_text())
            self.assertNotIn("EVAL_MCP_REDACT_SECRETS", (ws_dir / ".eval-mcp.json").read_text())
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


if __name__ == "__main__":
    unittest.main()
