import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { StartRunDialog } from "~/features/agent-eval/components/StartRunDialog";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="#mock">{children}</a>,
}));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("StartRunDialog", () => {
  it("avoids unbounded datalist DOM with 3,000 route groups, caps autocomplete suggestions at 60, and starts a run", async () => {
    const user = userEvent.setup();
    const groups = Array.from({ length: 3000 }, (_, i) => ({
      id: `rg_${i}`,
      name: `Group ${i}`,
      model_slug: `model-${String(i).padStart(4, "0")}`,
      status: "published" as const,
    }));
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: groups } as never);
    vi.spyOn(api.agents, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: [],
    } as never);
    const startRun = vi.spyOn(api.agentEval, "startEvalRun").mockResolvedValue({
      id: "evr_1",
    } as never);
    const onCreated = vi.fn();

    renderWithQueryClient(
      <StartRunDialog tenant="acme" suiteId="evs_1" onCreated={onCreated} onClose={vi.fn()} />,
    );

    const dialog = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "路由组 #1" })).not.toHaveAttribute(
        "data-slot",
        "select-trigger",
      ),
    );
    expect(document.querySelector("datalist")).toBeNull();
    expect(dialog.querySelectorAll("option").length).toBe(0);

    const modelInputs = screen.getAllByPlaceholderText("默认使用路由组的对外模型名");
    await user.click(modelInputs[0]!);
    await waitFor(() => {
      const options = screen.getAllByRole("option");
      expect(options.length).toBe(60);
    });
    await user.keyboard("{Escape}");

    const rg1 = screen.getByRole("combobox", { name: "路由组 #1" });
    await user.click(rg1);
    const search1 = await screen.findByPlaceholderText(/搜索|Search/);
    await fillInput(user, search1, "model-2999");
    await user.click(await screen.findByRole("option", { name: "Group 2999 (model-2999)" }));

    const rg2 = screen.getByRole("combobox", { name: "路由组 #2" });
    await user.click(rg2);
    const search2 = await screen.findByPlaceholderText(/搜索|Search/);
    await fillInput(user, search2, "model-0001");
    await user.click(await screen.findByRole("option", { name: "Group 1 (model-0001)" }));

    await user.click(dialog.querySelector<HTMLButtonElement>('button[type="submit"]')!);
    await waitFor(() => expect(startRun).toHaveBeenCalledTimes(1));
    expect(startRun).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { suite: "evs_1" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({
          arms: [
            expect.objectContaining({
              arm_key: "control",
              route_group_id: "rg_2999",
              requested_model: "model-2999",
            }),
            expect.objectContaining({
              arm_key: "candidate",
              route_group_id: "rg_1",
              requested_model: "model-0001",
            }),
          ],
        }),
      }),
    );
    expect(onCreated).toHaveBeenCalledWith({ id: "evr_1" });
  });
});
