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

  it("virtualizes large log output and copies full logs lazily on click", async () => {
    const lines = Array.from({ length: 200 }, (_, i) => `log-line-${String(i).padStart(3, "0")}`);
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
    expect(pre.textContent).toContain("log-line-000");
    expect(pre.textContent).not.toContain("log-line-199");
    expect(writeText).not.toHaveBeenCalled();

    const copyBtn = screen.getByRole("button", {
      name: `${i18n.t("common:actions.copy")} ${i18n.t("instances:logs.title")}`,
    });
    fireEvent.click(copyBtn);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(lines.join("\n")));
  });

  it("renders short logs directly without virtualization spacers", async () => {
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
    expect(pre.querySelectorAll('[aria-hidden="true"]')).toHaveLength(0);
  });
});
