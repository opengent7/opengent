import type { components } from "@opengent/sdk";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ROLLOUT_POLL_INTERVAL_MS } from "~/features/platform/api";
import { RuntimeRolloutsSection } from "~/features/platform/components/RuntimeRolloutsSection";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

type Runtime = components["schemas"]["RuntimeVersion"];
type Rollout = components["schemas"]["RuntimeRollout"];

const VERSION: Runtime = {
  id: "rtv_2",
  version: "0.5.0",
  image: `registry.example.com/opengent/runtime@sha256:${"b".repeat(64)}`,
  t3_version: "0.1.20",
  runtime_agent_version: "0.5.0",
  min_client_version: "",
  agent_constraints: {},
  features: ["trusted_issuer"],
  status: "published",
  is_default: true,
  blocked_reason: "",
  created_at: "2026-10-20T08:00:00Z",
};

const ACTIVE_ROLLOUT: Rollout = {
  id: "rrl_1",
  runtime_version_id: "rtv_2",
  strategy: "canary",
  canary_percent: 25,
  failure_threshold_percent: 20,
  status: "active",
  pause_reason: "",
  created_by: "usr_super",
  created_at: "2026-10-20T08:00:00Z",
  updated_at: "2026-10-20T08:00:00Z",
  progress: {
    pending: 2,
    waiting_image: 1,
    upgrading: 1,
    applied: 3,
    failed: 0,
    remaining_eligible: 4,
  },
};

const COMPLETED_ROLLOUT: Rollout = {
  ...ACTIVE_ROLLOUT,
  id: "rrl_2",
  strategy: "on_next_start",
  canary_percent: 100,
  status: "completed",
  created_at: "2026-10-19T08:00:00Z",
  updated_at: "2026-10-19T09:00:00Z",
};

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("RuntimeRolloutsSection rollback", () => {
  it("opens confirmation dialog with optional reason and calls rollbackRuntimeRollout", async () => {
    vi.spyOn(api.runtimes, "listRollouts").mockResolvedValue({ items: [ACTIVE_ROLLOUT] });
    const rolledBack: Rollout = {
      ...ACTIVE_ROLLOUT,
      status: "paused",
      pause_reason: "rollback: target runtime regression",
      rollback_status: "rolling_back",
      rolled_back_at: "2026-10-20T09:00:00Z",
      rollback_summary: {
        pending: 2,
        rolling_back: 1,
        rolled_back: 0,
        failed: 0,
        skipped_incompatible: 0,
        skipped_overridden: 0,
        skipped_not_applied: 1,
        waiting_active_op: 0,
      },
    };
    const rollback = vi.spyOn(api.runtimes, "rollbackRollout").mockResolvedValue(rolledBack);
    vi.spyOn(api.runtimes, "getRollout").mockResolvedValue(rolledBack);
    const user = userEvent.setup();
    renderWithQueryClient(<RuntimeRolloutsSection versions={[VERSION]} />);

    const rollbackBtn = await screen.findByRole("button", {
      name: i18n.t("platform:rollouts.rollback"),
    });
    await user.click(rollbackBtn);

    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(i18n.t("platform:rollouts.rollbackTitle", { version: "0.5.0" })),
    ).toBeVisible();
    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("platform:rollouts.rollback"),
    });
    expect(confirmBtn).toBeEnabled();

    await fillInput(
      user,
      within(dialog).getByLabelText(i18n.t("platform:rollouts.rollbackReason")),
      "target runtime regression",
    );
    await user.click(confirmBtn);

    await waitFor(() =>
      expect(rollback).toHaveBeenCalledWith({
        path: { rollout: "rrl_1" },
        body: { reason: "target runtime regression" },
      }),
    );
  });

  it("cursor-paginates rollouts (page_size 50) and polls only active/rolling_back IDs via getRollout until terminal", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const page1Completed: Rollout[] = Array.from({ length: 2 }, (_, idx) => ({
      ...COMPLETED_ROLLOUT,
      id: `rrl_old_${idx + 1}`,
    }));
    const activeOnPage2: Rollout = {
      ...ACTIVE_ROLLOUT,
      id: "rrl_active_201",
    };
    const listRollouts = vi
      .spyOn(api.runtimes, "listRollouts")
      .mockImplementation(async (args) =>
        args?.query?.page_token === "p2"
          ? { items: [activeOnPage2] }
          : { items: page1Completed, next_page_token: "p2" },
      );

    let pollCount = 0;
    const getRollout = vi.spyOn(api.runtimes, "getRollout").mockImplementation(async () => {
      pollCount += 1;
      if (pollCount === 1) {
        return {
          ...activeOnPage2,
          progress: { ...activeOnPage2.progress, applied: 9 },
        };
      }
      return {
        ...activeOnPage2,
        status: "completed",
        progress: { ...activeOnPage2.progress, pending: 0, upgrading: 0, applied: 10 },
      };
    });

    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderWithQueryClient(<RuntimeRolloutsSection versions={[VERSION]} />);

    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(1));
    expect(listRollouts).toHaveBeenLastCalledWith(
      expect.objectContaining({
        query: { page_size: 50 },
      }),
    );
    expect(getRollout).not.toHaveBeenCalled();

    const nextBtn = await screen.findByRole("button", { name: i18n.t("common:table.next") });
    await user.click(nextBtn);
    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(2));
    expect(listRollouts).toHaveBeenLastCalledWith(
      expect.objectContaining({
        query: { page_size: 50, page_token: "p2" },
      }),
    );

    expect(await screen.findByText(i18n.t("platform:rollouts.strategies.canary"))).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("platform:rollouts.create") })).toBeDisabled();
    listRollouts.mockClear();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(ROLLOUT_POLL_INTERVAL_MS + 200);
    });
    await waitFor(() => expect(getRollout).toHaveBeenCalledTimes(1));
    expect(getRollout).toHaveBeenLastCalledWith(
      expect.objectContaining({
        path: { rollout: "rrl_active_201" },
        signal: expect.any(AbortSignal),
      }),
    );
    expect(listRollouts).not.toHaveBeenCalled();
    const canaryRow = screen
      .getByText(i18n.t("platform:rollouts.strategies.canary"))
      .closest("tr")!;
    await waitFor(() =>
      expect(
        within(canaryRow).getByText(
          i18n.t("platform:rollouts.progressSummary", { applied: "9", total: "17" }),
        ),
      ).toBeVisible(),
    );
    expect(screen.getByRole("button", { name: i18n.t("platform:rollouts.create") })).toBeDisabled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(ROLLOUT_POLL_INTERVAL_MS + 200);
    });
    await waitFor(() => expect(getRollout).toHaveBeenCalledTimes(2));
    expect(listRollouts).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(within(canaryRow).getByText(i18n.t("status:runtimeRollout.completed"))).toBeVisible(),
    );
    expect(screen.getByRole("button", { name: i18n.t("platform:rollouts.create") })).toBeEnabled();

    getRollout.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ROLLOUT_POLL_INTERVAL_MS * 3);
    });
    expect(getRollout).not.toHaveBeenCalled();
    expect(listRollouts).not.toHaveBeenCalled();
  });

  it("does not poll paused rollouts and refreshes the list page instead of N detail GETs when >5 active", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const pausedRollouts: Rollout[] = Array.from({ length: 10 }, (_, idx) => ({
      ...ACTIVE_ROLLOUT,
      id: `rrl_paused_${idx}`,
      status: "paused",
      pause_reason: "manual hold",
    }));
    const listRollouts = vi
      .spyOn(api.runtimes, "listRollouts")
      .mockResolvedValue({ items: pausedRollouts });
    const getRollout = vi.spyOn(api.runtimes, "getRollout").mockResolvedValue(ACTIVE_ROLLOUT);

    const { unmount } = renderWithQueryClient(<RuntimeRolloutsSection versions={[VERSION]} />);
    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(1));
    listRollouts.mockClear();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(ROLLOUT_POLL_INTERVAL_MS * 2 + 200);
    });
    expect(getRollout).not.toHaveBeenCalled();
    expect(listRollouts).not.toHaveBeenCalled();
    unmount();

    const manyActive: Rollout[] = Array.from({ length: 6 }, (_, idx) => ({
      ...ACTIVE_ROLLOUT,
      id: `rrl_active_${idx}`,
      status: "active",
    }));
    listRollouts.mockResolvedValue({ items: manyActive });
    renderWithQueryClient(<RuntimeRolloutsSection versions={[VERSION]} />);
    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(1));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(ROLLOUT_POLL_INTERVAL_MS + 200);
    });
    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(2));
    expect(getRollout).not.toHaveBeenCalled();
  });
});
