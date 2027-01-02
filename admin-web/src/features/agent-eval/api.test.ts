import { describe, expect, it } from "vite-plus/test";

import {
  computeLiveArmComparisons,
  type EvalArmSpec,
  evalRunPollIntervalMs,
  type EvalTrial,
  isTrialActive,
  parseCommandArgs,
  trialTotalTokens,
} from "~/features/agent-eval/helpers";

function makeTrial(over: Partial<EvalTrial> = {}): EvalTrial {
  return {
    id: "evt_1",
    tenant_id: "tnt_1",
    run_id: "evr_1",
    suite_id: "evs_1",
    run_kind: "agent_eval",
    arm_key: "control",
    target_id: "tgt_1",
    route_group_id: "mrg_1",
    agent_version: "claude-code=2.1.300",
    max_concurrency: 1,
    status: "passed",
    grader_results: { passed: true },
    ledger_summary: {
      request_count: 2,
      attempt_count: 2,
      failover_count: 0,
      error_count: 0,
      input_tokens: 100,
      output_tokens: 50,
      cache_read_tokens: 20,
      cache_write_tokens: 10,
      reasoning_tokens: 5,
      total_latency_ms: 400,
      total_cost_amount: "0.012",
    },
    created_at: "2026-12-13T00:00:00Z",
    updated_at: "2026-12-13T00:00:00Z",
    ...over,
  };
}

describe("parseCommandArgs", () => {
  it("parses space-separated commands with quotes", () => {
    expect(parseCommandArgs('grep -q "FIXED BY AGENT" hello.txt')).toEqual([
      "grep",
      "-q",
      "FIXED BY AGENT",
      "hello.txt",
    ]);
    expect(parseCommandArgs("sh -c 'go test ./...'")).toEqual(["sh", "-c", "go test ./..."]);
  });

  it("parses newline-separated tokens verbatim", () => {
    expect(parseCommandArgs("sh\n-c\ngo test ./...")).toEqual(["sh", "-c", "go test ./..."]);
  });

  it("returns empty array for blank input", () => {
    expect(parseCommandArgs("   ")).toEqual([]);
  });
});

describe("isTrialActive", () => {
  it("detects queued/running statuses and active async drive states", () => {
    expect(isTrialActive({ status: "queued" })).toBe(true);
    expect(isTrialActive({ status: "running" })).toBe(true);
    expect(isTrialActive({ status: "passed", drive_state: "waiting_sandbox" })).toBe(true);
    expect(isTrialActive({ status: "passed", drive_state: "completed" })).toBe(false);
    expect(isTrialActive({ status: "infra_error", drive_state: "failed" })).toBe(false);
  });
});

describe("trialTotalTokens and computeLiveArmComparisons", () => {
  it("aggregates tokens, pass rates, latency, and cost per arm", () => {
    const arms: EvalArmSpec[] = [
      { arm_key: "control", route_group_id: "mrg_1", agent_version: "claude-code=2.1.300" },
      { arm_key: "candidate", route_group_id: "mrg_2", agent_version: "codex=0.162.1" },
    ];
    const trials: EvalTrial[] = [
      makeTrial({ id: "evt_1", arm_key: "control", status: "passed" }),
      makeTrial({
        id: "evt_2",
        arm_key: "control",
        status: "failed",
        ledger_summary: {
          request_count: 1,
          attempt_count: 2,
          failover_count: 1,
          error_count: 0,
          input_tokens: 50,
          output_tokens: 25,
          cache_read_tokens: 0,
          cache_write_tokens: 0,
          reasoning_tokens: 0,
          total_latency_ms: 200,
          total_cost_amount: "0.008",
        },
      }),
      makeTrial({ id: "evt_3", arm_key: "candidate", status: "blocked" }),
    ];

    expect(trialTotalTokens(trials[0]!)).toBe(185);

    const summary = computeLiveArmComparisons(arms, trials);
    expect(summary).toHaveLength(2);
    expect(summary[0]).toMatchObject({
      arm_key: "control",
      trials_total: 2,
      trials_passed: 1,
      trials_failed: 1,
      trials_blocked: 0,
      trials_infra_error: 0,
      pass_rate: 0.5,
      total_tokens: 260,
      total_failovers: 1,
      avg_latency_ms: 200,
      total_cost_amount: "0.02",
    });
    expect(summary[1]).toMatchObject({
      arm_key: "candidate",
      trials_total: 1,
      trials_passed: 0,
      trials_blocked: 1,
      pass_rate: 0,
    });
  });
});

describe("evalRunPollIntervalMs", () => {
  it.each([
    [0, 3000],
    [1, 3000],
    [100, 3000],
    [101, 8000],
    [500, 8000],
    [501, 15_000],
    [2000, 15_000],
  ] as const)("scales poll interval for %d trials to %d ms", (count, expected) => {
    expect(evalRunPollIntervalMs(count)).toBe(expected);
  });
});
