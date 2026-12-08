import { describe, expect, it } from "vite-plus/test";

import { buildCreateModelKeyBody } from "~/features/model-keys/components/CreateModelKeyDialog";

describe("buildCreateModelKeyBody", () => {
  it("preserves all budget and concurrency limit fields when set", () => {
    expect(
      buildCreateModelKeyBody({
        project_id: "prj_1",
        name: "ci-key",
        ttl_days: 30,
        model_patterns: ["claude-*"],
        budget_usd_daily: 10,
        budget_usd_monthly: 100,
        budget_tokens_daily: 500_000,
        max_concurrency: 4,
      }),
    ).toEqual({
      project_id: "prj_1",
      name: "ci-key",
      ttl_days: 30,
      model_patterns: ["claude-*"],
      budget_usd_daily: 10,
      budget_usd_monthly: 100,
      budget_tokens_daily: 500_000,
      max_concurrency: 4,
    });
  });

  it("omits empty name, empty model_patterns, and undefined limits", () => {
    expect(
      buildCreateModelKeyBody({
        project_id: "prj_1",
        name: "",
        ttl_days: 7,
        model_patterns: [],
      }),
    ).toEqual({
      project_id: "prj_1",
      name: undefined,
      ttl_days: 7,
      model_patterns: undefined,
    });
  });
});
