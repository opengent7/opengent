import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RecordFixtureDialog } from "~/features/agent-eval/components/RecordFixtureDialog";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("RecordFixtureDialog", () => {
  it("disables background evalRunDetailQuery polling over 30s even while trials are active", async () => {
    vi.useFakeTimers({
      toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"],
    });
    vi.spyOn(api.agentEval, "listEvalRuns").mockResolvedValue({
      items: [{ id: "run_active_1", status: "running" }],
    } as never);
    const getEvalRun = vi.spyOn(api.agentEval, "getEvalRun").mockResolvedValue({
      run: { id: "run_active_1", status: "running" },
      trials: [{ id: "trial_running_1", arm_key: "baseline", status: "running" }],
    } as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <RecordFixtureDialog tenant="acme" suiteId="suite_1" onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    for (let i = 0; i < 10 && getEvalRun.mock.calls.length === 0; i += 1) {
      await act(async () => {
        vi.advanceTimersByTime(1);
        await Promise.resolve();
      });
    }

    expect(getEvalRun).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("dialog")).toBeInTheDocument();

    for (let i = 0; i < 10; i += 1) {
      await act(async () => {
        vi.advanceTimersByTime(3_000);
        await Promise.resolve();
        await Promise.resolve();
      });
    }

    expect(getEvalRun).toHaveBeenCalledTimes(1);
  });
});
