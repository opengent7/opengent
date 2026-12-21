import { screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EvalSuiteDetailPage } from "~/features/agent-eval/components/EvalSuiteDetailPage";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...rest }: { children: React.ReactNode }) => <a {...rest}>{children}</a>,
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/shell/context", () => ({
  useCurrentTenant: () => ({ id: "tnt_acme", slug: "acme", name: "Acme", status: "active" }),
}));

afterEach(() => vi.restoreAllMocks());

describe("EvalSuiteDetailPage", () => {
  it("formats EvalSecretScanFinding objects cleanly without [object Object]", async () => {
    vi.spyOn(api.agentEval, "getEvalSuite").mockResolvedValue({
      id: "evs_1",
      tenant_id: "tnt_acme",
      project_id: "prj_1",
      name: "Core Suite",
      description: "",
      seed_kind: "git_ref",
      seed_ref: "https://example.com/repo.git@main",
      seed_digest: "",
      verify_recipe: {},
      capture_enabled: false,
      capture_epoch: 1,
      created_by: "usr_1",
      created_at: "2026-12-10T00:00:00Z",
      updated_at: "2026-12-10T00:00:00Z",
    });
    vi.spyOn(api.agentEval, "listEvalRuns").mockResolvedValue({ items: [] });
    vi.spyOn(api.agentEval, "listEvalRecordedFixtures").mockResolvedValue({
      items: [
        {
          id: "evf_1",
          tenant_id: "tnt_acme",
          suite_id: "evs_1",
          source_trial_id: "evt_1",
          source_kind: "eval_trial",
          name: "Recorded Fixture",
          secret_scan_status: "blocked",
          secret_scan_findings: [{ rule: "openai_api_key", turn_index: 1, field: "response_body" }],
          created_by: "usr_1",
          created_at: "2026-12-10T00:00:00Z",
          updated_at: "2026-12-10T00:00:00Z",
        },
      ],
    });

    renderWithQueryClient(<EvalSuiteDetailPage tenant="acme" suiteId="evs_1" tab="fixtures" />);

    expect(await screen.findByText(/openai_api_key \(#1 \/ response_body\)/)).toBeVisible();
    expect(screen.queryByText(/\[object Object\]/)).toBeNull();
  });
});
