import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayPolicy } from "~/features/model-gateway/api";
import { PolicyDialog } from "~/features/model-gateway/components/PolicyDialog";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const POLICY: GatewayPolicy = {
  id: "mgpol_01j9example0000000000000001",
  tenant_id: "tnt_acme",
  name: "Cap overnight tokens",
  description: "Limit output tokens overnight",
  enabled: true,
  priority: 50,
  mode: "enforce",
  conditions: { model_slugs: ["claude-*"] },
  actions: { cap_max_tokens: 4096 },
  created_at: "2026-12-07T00:00:00Z",
  updated_at: "2026-12-07T00:00:00Z",
};

function setup(count = 0) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: {},
  } as never);
  const update = vi.spyOn(api.modelGatewayPolicies, "update").mockResolvedValue(POLICY);
  const onClose = vi.fn();
  const refs = Array.from({ length: count }, (_, i) => ({
    id: "ref_" + i,
    name: "Reference " + i,
    model_slug: "slug_" + i,
  }));
  renderWithQueryClient(
    <PolicyDialog
      tenant="acme"
      policy={POLICY}
      projects={refs as never[]}
      providers={refs as never[]}
      routeGroups={refs as never[]}
      onClose={onClose}
    />,
  );
  return { update, onClose };
}

describe("PolicyDialog unsaved draft guard", () => {
  it("closes an untouched policy right away", async () => {
    const user = userEvent.setup();
    const { onClose } = setup();
    await user.click(await screen.findByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("asks before discarding edits and saves without prompting", async () => {
    const user = userEvent.setup();
    const { update, onClose } = setup();
    await user.type(await screen.findByLabelText("策略名称"), " v2");
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "取消" }).at(-1)!);
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });
});

it("bounds large policy lists and saves a project from the last search result", async () => {
  const { update } = setup(5000);
  const input = await screen.findByRole("textbox", { name: /限定项目/ });
  expect(input).toHaveAttribute("placeholder", "输入关键词搜索…");
  expect(screen.getAllByRole("button").length).toBeLessThan(220);
  expect(screen.queryByText("Reference 4999")).toBeNull();
  fireEvent.change(input, { target: { value: "ref_4999" } });
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Reference 4999" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalled());
  expect(update.mock.calls[0]?.[0].body.conditions?.project_ids).toEqual(["ref_4999"]);
});
