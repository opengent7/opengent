import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceLogsCard } from "~/features/instances/components/InstanceLogsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Instance = components["schemas"]["Instance"];

const RUNNING_INSTANCE = {
  id: "ins_logs_1",
  name: "dev-box",
  state: "running",
} as Instance;

const STOPPED_INSTANCE = {
  ...RUNNING_INSTANCE,
  state: "stopped",
} as Instance;

afterEach(() => vi.restoreAllMocks());

describe("InstanceLogsCard", () => {
  it("shows not-running notice when instance is stopped", () => {
    renderWithQueryClient(<InstanceLogsCard tenant="acme" instance={STOPPED_INSTANCE} />);
    expect(screen.getByText(i18n.t("instances:logs.notRunning"))).toBeVisible();
  });

  it("bounds initial rendered log payload while preserving wrapping, expands progressively to all lines, and copies full logs lazily", async () => {
    const pad = "x".repeat(50 * 1024);
    const lines = Array.from(
      { length: 200 },
      (_, i) => `log-line-${String(i).padStart(3, "0")} ${pad}`,
    );
    vi.spyOn(api.instances, "getLogs").mockResolvedValue({
      lines,
      truncated: false,
      collected_at: "2026-12-01T00:00:00Z",
    });
    const user = userEvent.setup();
    const writeText = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);

    renderWithQueryClient(<InstanceLogsCard tenant="acme" instance={RUNNING_INSTANCE} />);
    await user.click(screen.getByRole("button", { name: i18n.t("instances:logs.load") }));

    const pre = await screen.findByLabelText(i18n.t("instances:logs.title"));
    expect(pre.className).toContain("whitespace-pre-wrap");
    expect(pre.className).toContain("break-all");
    expect(pre.className).not.toMatch(/\bwhitespace-pre\b(?!-)/);
    expect(pre.textContent).toContain("log-line-199");
    expect(pre.textContent).not.toContain("log-line-000");
    expect(pre.textContent!.length).toBeLessThan(200_000);
    expect(writeText).not.toHaveBeenCalled();

    const copyBtn = screen.getByRole("button", {
      name: `${i18n.t("common:actions.copy")} ${i18n.t("instances:logs.title")}`,
    });
    fireEvent.click(copyBtn);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(lines.join("\n")));

    let clicks = 0;
    while (screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })) {
      await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
      clicks += 1;
      if (clicks > 10) break;
    }
    expect(clicks).toBeGreaterThan(0);
    expect(clicks).toBeLessThanOrEqual(8);
    expect(pre.textContent).toContain("log-line-000");
    expect(pre.textContent).toContain("log-line-199");
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })).toBeNull();
  });

  it("renders short logs directly with wrapping and without Show more", async () => {
    vi.spyOn(api.instances, "getLogs").mockResolvedValue({
      lines: ["alpha", "beta"],
      truncated: false,
      collected_at: "2026-12-01T00:00:00Z",
    });
    const user = userEvent.setup();

    renderWithQueryClient(<InstanceLogsCard tenant="acme" instance={RUNNING_INSTANCE} />);
    await user.click(screen.getByRole("button", { name: i18n.t("instances:logs.load") }));

    const pre = await screen.findByLabelText(i18n.t("instances:logs.title"));
    expect(pre.textContent).toBe("alpha\nbeta");
    expect(pre.className).toContain("whitespace-pre-wrap");
    expect(pre.className).toContain("break-all");
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })).toBeNull();
  });
});
