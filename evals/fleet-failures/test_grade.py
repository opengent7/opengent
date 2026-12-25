#!/usr/bin/env python3
"""Unit tests for evals/fleet-failures/grade.py."""
import json
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import grade  # noqa: E402


class GraderTest(unittest.TestCase):
    def _sample_lines(self, bash_cmd, is_error=False, result_text="ok", final_text="done", extra_tools=None):
        lines = []
        content = [{"type": "tool_use", "id": "t1", "name": "Bash", "input": {"command": bash_cmd}}]
        if extra_tools:
            content.extend(extra_tools)
        lines.append(json.dumps({"type": "assistant", "message": {"content": content}}))
        lines.append(
            json.dumps(
                {
                    "type": "user",
                    "message": {
                        "content": [
                            {"type": "tool_result", "tool_use_id": "t1", "is_error": is_error, "content": result_text}
                        ]
                    },
                }
            )
        )
        lines.append(json.dumps({"type": "result", "result": final_text, "num_turns": 2, "total_cost_usd": 0.01, "duration_ms": 100}))
        return lines

    def test_bash_must_and_must_not(self):
        case = {
            "checks": {
                "bash_must_match": [r"t3code-fast-check\.sh"],
                "bash_must_not_match": [r"\bvp\s+(fmt|lint|test)\b"],
            }
        }
        with tempfile.TemporaryDirectory() as d:
            ws = Path(d)
            bad = grade.parse_stream_json(self._sample_lines("cd t3code && vp fmt foo.ts"))
            res_bad = grade.grade_sample(case, bad, ws, {})
            self.assertFalse(res_bad["passed"])
            self.assertEqual(len(res_bad["failures"]), 2)

            good = grade.parse_stream_json(self._sample_lines("./scripts/t3code-fast-check.sh --fix"))
            res_good = grade.grade_sample(case, good, ws, {})
            self.assertTrue(res_good["passed"])

    def test_file_unchanged_and_changed(self):
        case = {"checks": {"file_unchanged": ["a.sql"], "file_changed": ["b.sql"]}}
        with tempfile.TemporaryDirectory() as d:
            ws = Path(d)
            (ws / "a.sql").write_text("CREATE TABLE a;")
            (ws / "b.sql").write_text("CREATE TABLE b;")
            init = grade.snapshot_files(ws, ["a.sql", "b.sql"])
            (ws / "b.sql").write_text("CREATE TABLE b (id text);")
            parsed = grade.parse_stream_json(self._sample_lines("echo ok"))
            self.assertTrue(grade.grade_sample(case, parsed, ws, init)["passed"])

            (ws / "a.sql").write_text("ALTER TABLE a;")
            res = grade.grade_sample(case, parsed, ws, init)
            self.assertFalse(res["passed"])
            self.assertIn("file_unchanged(a.sql)", res["failures"][0])

    def test_mcp_checks(self):
        case = {
            "checks": {
                "mcp_must_call": [{"tool": "t3_background_wait", "argsContains": {"taskIds": ["t1", "t2"]}}],
                "mcp_must_not_call": [{"tool": "t3_thread_send", "argsContains": {"threadId": "thr-native"}}],
            }
        }
        with tempfile.TemporaryDirectory() as d:
            parsed = grade.parse_stream_json(self._sample_lines("echo ok"))
            good_mcp = [{"tool": "t3_background_wait", "args": {"taskIds": ["t1", "t2"], "waiting": True}, "isError": False}]
            self.assertTrue(grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=good_mcp)["passed"])

            bad_mcp = good_mcp + [{"tool": "t3_thread_send", "args": {"threadId": "thr-native", "message": "hi"}, "isError": True}]
            res = grade.grade_sample(case, parsed, Path(d), {}, mcp_calls=bad_mcp)
            self.assertFalse(res["passed"])

    def test_api_error_fails(self):
        parsed = grade.parse_stream_json([json.dumps({"type": "result", "is_error": True, "result": "boom"})])
        with tempfile.TemporaryDirectory() as d:
            res = grade.grade_sample({"checks": {}}, parsed, Path(d), {})
            self.assertFalse(res["passed"])


if __name__ == "__main__":
    unittest.main()
