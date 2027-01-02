import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProjectLlmBudgetCard } from "~/features/projects/components/ProjectLlmBudgetCard";
import { ProjectQuotaTab } from "~/features/projects/components/ProjectQuotaTab";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

const PROJECT: components["schemas"]["Project"] = {
  id: "prj_1",
  slug: "core",
  name: "Core",
  description: "",
  status: "active",
  member_count: 1,
  instance_count: 0,
  model_key_issuers: "inherit",
  created_at: "2026-10-01T00:00:00Z",
};

beforeEach(() => {
  vi.spyOn(api.quotas, "getProject").mockResolvedValue({
    limits: { instances: 5 },
    usage: {
      instances: 1,
      running_instances: 1,
      cpu_cores: 2,
      memory_gib: 4,
      storage_gib: 20,
      custom_images: 0,
    },
  } as never);
  vi.spyOn(api.projects, "getLlmBudget").mockResolvedValue({
    project_id: "prj_1",
    usage_usd_daily: 0,
    usage_usd_monthly: 0,
    usage_tokens_daily: 0,
  } as never);
});

afterEach(() => vi.restoreAllMocks());

describe("ProjectQuotaTab inline editing", () => {
  it("distinguishes blank (unlimited) from 0 (disallow), validates per field, and renders inline mutation errors", async () => {
    const user = userEvent.setup();
    const setProject = vi
      .spyOn(api.quotas, "setProject")
      .mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "quota failed", {}, "req_q_500"))
      .mockResolvedValueOnce({} as never);

    renderWithQueryClient(<ProjectQuotaTab tenant="acme" project={PROJECT} />);
    expect(await screen.findByText(i18n.t("projects:quota.editHelp"))).toBeVisible();

    const save = await screen.findByRole("button", { name: i18n.t("common:actions.save") });
    expect(save).toBeDisabled();

    const customImages = screen.getByLabelText(i18n.t("config:quotas.keys.custom_images"));
    await fillInput(user, customImages, "-1");
    expect(customImages).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText(i18n.t("config:quotas.invalid"))).toBeVisible();
    expect(save).toBeDisabled();

    await user.clear(customImages);
    await fillInput(user, customImages, "0");
    expect(customImages).not.toHaveAttribute("aria-invalid");
    expect(save).toBeEnabled();

    const instances = screen.getByLabelText(i18n.t("config:quotas.keys.instances"));
    await user.clear(instances);

    await user.click(save);
    expect(await screen.findByText(/req_q_500/)).toBeVisible();

    await user.click(save);
    await waitFor(() =>
      expect(setProject).toHaveBeenLastCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { project: "prj_1" },
        body: { custom_images: 0 },
      }),
    );
  });
});

describe("ProjectLlmBudgetCard", () => {
  it("does not mark dirty when typing 0 on unlimited fields, validates per field and daily <= monthly, supports step=any for 0.0001, and renders inline errors", async () => {
    const user = userEvent.setup();
    const onDirty = vi.fn();
    const updateBudget = vi
      .spyOn(api.projects, "updateLlmBudget")
      .mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "budget fail", {}, "req_b_500"))
      .mockResolvedValueOnce({
        project_id: "prj_1",
        budget_usd_daily: 0.0001,
        budget_usd_monthly: 10,
        usage_usd_daily: 0,
        usage_usd_monthly: 0,
        usage_tokens_daily: 0,
      });

    renderWithQueryClient(
      <ProjectLlmBudgetCard tenant="acme" project={PROJECT} onDirtyChange={onDirty} />,
    );

    const daily = await screen.findByLabelText(i18n.t("projects:llmBudget.budgetUsdDaily"));
    const monthly = screen.getByLabelText(i18n.t("projects:llmBudget.budgetUsdMonthly"));
    const tokens = screen.getByLabelText(i18n.t("projects:llmBudget.budgetTokensDaily"));
    const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });

    expect(daily.closest("form")).not.toBeNull();
    expect(daily).toHaveAttribute("step", "any");
    expect(monthly).toHaveAttribute("step", "any");
    expect(save).toBeDisabled();

    await fillInput(user, daily, "0");
    await fillInput(user, monthly, "0");
    await fillInput(user, tokens, "0");
    expect(save).toBeDisabled();
    expect(onDirty).not.toHaveBeenCalledWith(true);

    await user.clear(daily);
    await fillInput(user, daily, "50");
    await user.clear(monthly);
    await fillInput(user, monthly, "10");
    expect(daily).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText(i18n.t("projects:llmBudget.dailyExceedsMonthly"))).toBeVisible();
    expect(save).toBeDisabled();

    await user.clear(daily);
    await fillInput(user, daily, "0.00001");
    expect(screen.getByText(i18n.t("projects:llmBudget.invalidDailyUsd"))).toBeVisible();
    expect(save).toBeDisabled();

    await user.clear(daily);
    await fillInput(user, daily, "0.0001");
    expect(daily).not.toHaveAttribute("aria-invalid");
    expect(save).toBeEnabled();

    await user.click(save);
    expect(await screen.findByText(/req_b_500/)).toBeVisible();

    await user.click(save);
    await waitFor(() =>
      expect(updateBudget).toHaveBeenLastCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { project: "prj_1" },
        body: {
          budget_usd_daily: 0.0001,
          budget_usd_monthly: 10,
          budget_tokens_daily: 0,
        },
      }),
    );
  });
});
