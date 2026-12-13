---
name: Test Quality
description: Grades whether code changes include focused, defect-catching regression tests without redundant, tautological, or internal-mock-coupled surplus tests.
scopeMode: task
passingScore: 0.5
samplingRate: 100
x-opengent:
  version: 1
  excludeFromApplicable:
    - insufficient_evidence
labels:
  - value: well_tested
    score: 1.0
    description: Added or existing tests catch the change's real regression risks with independent defect-detection value, or the task is legitimately exempt (pure docs/config/layout tweak with matching verification).
  - value: insufficient_evidence
    score: 0.5
    description: Non-code task (pure Q&A, research, ops/packaging without committed code diff) excluded from applicable test pass-rate calculation and failure aggregation.
  - value: surplus_tests
    score: 0.4
    description: Coverage is present, but added cases restate source literals, duplicate branches, mock internal modules instead of external boundaries, or assert visual CSS layout without a layout engine.
  - value: missing_or_partial_coverage
    score: 0.2
    description: Non-exempt behavior change or bug fix omits tests for the changed path or key edge/error cases, or its assertions would still pass if the fix were reverted.
---

# Rubric

Judge the test changes and executed verification evidence delivered for the task against actual production code changes.

1. **Non-code / exempt tasks**:
   - Pure Q&A, planning interviews, remote host setup, or standalone packaging runs with no committed repository source diff -> return `insufficient_evidence` (score `0.5`, excluded from applicable test pass rate).
   - Pure documentation, copy, or visual CSS tweaks verified with the appropriate doc/lint/build check -> return `well_tested` if verified cleanly.

2. **Coverage (`missing_or_partial_coverage`)**:
   - Every bug fix requires a focused regression test that would fail if the fix were reverted.
   - Every feature or contract change must exercise the modified code path, key error/edge branches, and cross-repo contracts when touching `t3code/` or Gateway boundaries.
   - Compiling a test without executing it does not count as executed coverage.

3. **Surplus check (`surplus_tests`)**:
   - For each added test, verify what real production regression would make it fail that no other test catches.
   - Flag tests that merely assert copied constants/literals, duplicate existing branches, mock internal stores/components instead of external boundaries, or assert visual layout in `happy-dom` / `jsdom`.

Guardrails:

- If a task has both missing coverage on an important path and surplus tests elsewhere, return `missing_or_partial_coverage` (higher severity).
- Never assign `missing_or_partial_coverage` solely because trace text was truncated; mark `evidence_pending` when diff/test evidence could not be read.
- Select exactly one label, assign a normalized `category`, cite specific test files/cases in `evidenceRefs`, and summarize in 1–3 concise sentences without secrets.
