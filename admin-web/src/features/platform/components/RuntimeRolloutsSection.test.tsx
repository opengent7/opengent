import type { components } from "@opengent/sdk";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RuntimeRolloutsSection } from "~/features/platform/components/RuntimeRolloutsSection";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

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
    const rollback = vi.spyOn(api.runtimes, "rollbackRollout").mockResolvedValue({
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
    });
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

    await user.type(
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

  it("paginates full rollout history and restricts 15s polling to page 1 only", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const listRollouts = vi
      .spyOn(api.runtimes, "listRollouts")
      .mockImplementation(async (args) =>
        args?.query?.page_token === "p2"
          ? { items: [COMPLETED_ROLLOUT] }
          : { items: [ACTIVE_ROLLOUT], next_page_token: "p2" },
      );

    renderWithQueryClient(<RuntimeRolloutsSection versions={[VERSION]} />);

    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(1));
    expect(listRollouts).toHaveBeenLastCalledWith(
      expect.objectContaining({ query: { page_size: 200 } }),
    );
    expect(screen.getByRole("button", { name: i18n.t("platform:rollouts.create") })).toBeDisabled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });

    expect(listRollouts).toHaveBeenCalledTimes(2);
    expect(listRollouts.mock.calls.every(([args]) => args?.query?.page_token === undefined)).toBe(
      true,
    );

    fireEvent.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));

    await waitFor(() => expect(listRollouts).toHaveBeenCalledTimes(3));
    expect(listRollouts).toHaveBeenLastCalledWith(
      expect.objectContaining({ query: { page_size: 200, page_token: "p2" } }),
    );
    expect(
      await screen.findByText(i18n.t("platform:rollouts.strategies.on_next_start")),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("platform:rollouts.create") })).toBeDisabled();

    listRollouts.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_500);
    });
    expect(listRollouts).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: i18n.t("common:table.prev") }));
    await waitFor(() =>
      expect(screen.getByText(i18n.t("platform:rollouts.strategies.canary"))).toBeVisible(),
    );
  });
});
