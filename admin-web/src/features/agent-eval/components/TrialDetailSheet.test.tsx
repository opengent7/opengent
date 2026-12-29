import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TrialDetailSheet } from "~/features/agent-eval/components/TrialDetailSheet";
import { i18n } from "~/i18n";

type EvalTrial = components["schemas"]["EvalTrial"];
type EvalTrialPayload = components["schemas"]["EvalTrialPayload"];

function makeTrial(id: string): EvalTrial {
  return {
    id,
    tenant_id: "tnt_acme",
    run_id: "evr_1",
    suite_id: "evs_1",
    run_kind: "agent_eval",
    arm_key: "control",
    target_id: "tgt_1",
    route_group_id: "mrg_1",
    requested_model: "claude-sonnet",
    agent_version: "1.0.0",
    instance_id: "ins_eval_1",
    instance_state: "deleting",
    seed_status: "ready",
    drive_state: "completed",
    drive_attempts: 1,
    max_concurrency: 1,
    status: "passed",
    grader_results: { passed: true },
    ledger_summary: {
      request_count: 1,
      attempt_count: 1,
      failover_count: 0,
      error_count: 0,
      input_tokens: 100,
      output_tokens: 50,
      cache_read_tokens: 0,
      cache_write_tokens: 0,
      reasoning_tokens: 0,
      total_latency_ms: 500,
      total_cost_amount: "0.01",
    },
    started_at: "2026-12-01T00:00:00Z",
    finished_at: "2026-12-01T00:01:00Z",
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:01:00Z",
  };
}

function makePayload(index: number, over: Partial<EvalTrialPayload> = {}): EvalTrialPayload {
  return {
    id: `evp_${index}`,
    trial_id: "evt_1",
    request_id: `req_${String(index).padStart(4, "0")}`,
    request_body: `{"turn":${index},"role":"user"}`,
    response_body: `{"turn":${index},"role":"assistant"}`,
    truncated: false,
    occurred_at: "2026-12-01T00:01:00Z",
    expires_at: "2026-12-20T00:00:00Z",
    ...over,
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("TrialDetailSheet payload boundary matrix", () => {
  it("handles 0 captured payloads cleanly", async () => {
    const user = userEvent.setup();
    const trial = makeTrial("evt_empty");
    vi.spyOn(api.agentEval, "getEvalTrial").mockResolvedValue(trial);
    vi.spyOn(api.agentEval, "listEvalTrialPayloads").mockResolvedValue({ items: [] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={client}>
        <TrialDetailSheet tenant="acme" initialTrial={trial} onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.loadPayloads") }),
    );
    expect(await screen.findByText(i18n.t("agentEval:trialSheet.payloadsEmpty"))).toBeVisible();
  });

  it("auto-expands a single small turn (<= 32KB) and allows collapsing it on click", async () => {
    const user = userEvent.setup();
    const trial = makeTrial("evt_single_small");
    const single = makePayload(0, {
      request_body: '{"prompt":"Fix hello.txt"}',
      response_body: '{"reply":"Done."}',
    });
    vi.spyOn(api.agentEval, "getEvalTrial").mockResolvedValue(trial);
    vi.spyOn(api.agentEval, "listEvalTrialPayloads").mockResolvedValue({ items: [single] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={client}>
        <TrialDetailSheet tenant="acme" initialTrial={trial} onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.loadPayloads") }),
    );
    expect(await screen.findByText('{"prompt":"Fix hello.txt"}')).toBeVisible();
    const toggle = screen.getByRole("button", { name: /req_0000/ });
    expect(toggle).toHaveAttribute("aria-expanded", "true");

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText('{"prompt":"Fix hello.txt"}')).not.toBeInTheDocument();
  });

  it("keeps a single large turn (> 32KB) collapsed, caps preview at 32,768 chars, copies full body, and expands via Show full", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    const trial = makeTrial("evt_single_large");
    const fullRequest = `${"A".repeat(32_768)}TAIL_REQUEST_MARKER`;
    const fullResponse = `${"B".repeat(32_768)}TAIL_RESPONSE_MARKER`;
    const singleLarge = makePayload(0, {
      request_body: fullRequest,
      response_body: fullResponse,
      truncated: true,
    });
    vi.spyOn(api.agentEval, "getEvalTrial").mockResolvedValue(trial);
    vi.spyOn(api.agentEval, "listEvalTrialPayloads").mockResolvedValue({ items: [singleLarge] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={client}>
        <TrialDetailSheet tenant="acme" initialTrial={trial} onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.loadPayloads") }),
    );
    const toggle = await screen.findByRole("button", { name: /req_0000/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(toggle).getByText(i18n.t("agentEval:trialSheet.truncated"))).toBeVisible();
    expect(screen.getByRole("dialog").querySelectorAll("pre")).toHaveLength(0);

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");

    const pres = screen.getByRole("dialog").querySelectorAll("pre");
    expect(pres).toHaveLength(2);
    expect(pres[0]!.textContent).toHaveLength(32_768);
    expect(pres[0]!.textContent).not.toContain("TAIL_REQUEST_MARKER");
    expect(pres[1]!.textContent).toHaveLength(32_768);
    expect(pres[1]!.textContent).not.toContain("TAIL_RESPONSE_MARKER");

    const copyReqBtn = screen.getByRole("button", {
      name: `${i18n.t("common:actions.copy")} ${i18n.t("agentEval:trialSheet.requestBody")}`,
    });
    await user.click(copyReqBtn);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(fullRequest));

    const showFullButtons = screen.getAllByRole("button", {
      name: i18n.t("agentEval:trialSheet.showFull"),
    });
    expect(showFullButtons).toHaveLength(2);

    await user.click(showFullButtons[0]!);
    expect(screen.getByRole("dialog").querySelectorAll("pre")[0]!.textContent).toBe(fullRequest);
    expect(screen.getByRole("dialog").querySelectorAll("pre")[1]!.textContent).toHaveLength(32_768);

    await user.click(screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.showLess") }));
    expect(screen.getByRole("dialog").querySelectorAll("pre")[0]!.textContent).toHaveLength(32_768);
  });

  it.each([
    { count: 25, expectShowMore: false, initialShown: 25 },
    { count: 26, expectShowMore: true, initialShown: 25 },
    { count: 200, expectShowMore: true, initialShown: 25 },
  ])(
    "paginates $count turns collapsed by default (initialShown=$initialShown, showMore=$expectShowMore)",
    async ({ count, expectShowMore, initialShown }) => {
      const user = userEvent.setup();
      const trial = makeTrial(`evt_${count}`);
      const items = Array.from({ length: count }, (_, i) => makePayload(i));
      vi.spyOn(api.agentEval, "getEvalTrial").mockResolvedValue(trial);
      vi.spyOn(api.agentEval, "listEvalTrialPayloads").mockResolvedValue({ items });
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

      render(
        <QueryClientProvider client={client}>
          <TrialDetailSheet tenant="acme" initialTrial={trial} onClose={vi.fn()} />
        </QueryClientProvider>,
      );

      await user.click(
        screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.loadPayloads") }),
      );
      await screen.findByText("req_0000");

      const dialog = screen.getByRole("dialog");
      expect(dialog.querySelectorAll("pre")).toHaveLength(0);
      expect(dialog.querySelectorAll("button[aria-expanded]")).toHaveLength(initialShown);

      const showMore = screen.queryByRole("button", { name: i18n.t("common:actions.showMore") });
      if (!expectShowMore) {
        expect(showMore).toBeNull();
        return;
      }

      expect(showMore).toBeVisible();
      await user.click(showMore!);
      expect(dialog.querySelectorAll("button[aria-expanded]")).toHaveLength(Math.min(count, 50));

      const firstTurn = screen.getByRole("button", { name: /req_0000/ });
      await user.click(firstTurn);
      expect(firstTurn).toHaveAttribute("aria-expanded", "true");
      expect(dialog.querySelectorAll("pre")).toHaveLength(2);
    },
  );

  it("resets payload load, pagination, and expansion state when switching trials", async () => {
    const user = userEvent.setup();
    const trialA = makeTrial("evt_a");
    const trialB = makeTrial("evt_b");
    const itemsA = Array.from({ length: 30 }, (_, i) => makePayload(i, { trial_id: "evt_a" }));
    const itemsB = Array.from({ length: 30 }, (_, i) =>
      makePayload(i, { id: `evp_b_${i}`, trial_id: "evt_b", request_id: `req_b_${i}` }),
    );
    vi.spyOn(api.agentEval, "getEvalTrial").mockImplementation(async ({ path }) =>
      path.trial === "evt_a" ? trialA : trialB,
    );
    const listPayloads = vi
      .spyOn(api.agentEval, "listEvalTrialPayloads")
      .mockImplementation(async ({ path }) => ({
        items: path.trial === "evt_a" ? itemsA : itemsB,
      }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TrialDetailSheet tenant="acme" initialTrial={trialA} onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.loadPayloads") }),
    );
    await screen.findByText("req_0000");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(screen.getByRole("dialog").querySelectorAll("button[aria-expanded]")).toHaveLength(30);
    await user.click(screen.getByRole("button", { name: /req_0000/ }));
    expect(screen.getByRole("dialog").querySelectorAll("pre")).toHaveLength(2);
    expect(listPayloads).toHaveBeenCalledTimes(1);

    rerender(
      <QueryClientProvider client={client}>
        <TrialDetailSheet tenant="acme" initialTrial={trialB} onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(screen.getByRole("dialog").querySelectorAll("pre")).toHaveLength(0);
    expect(listPayloads).toHaveBeenCalledTimes(1);

    await user.click(
      screen.getByRole("button", { name: i18n.t("agentEval:trialSheet.loadPayloads") }),
    );
    await screen.findByText("req_b_0");
    expect(screen.getByRole("dialog").querySelectorAll("button[aria-expanded]")).toHaveLength(25);
    expect(screen.getByRole("dialog").querySelectorAll("pre")).toHaveLength(0);
  });
});
