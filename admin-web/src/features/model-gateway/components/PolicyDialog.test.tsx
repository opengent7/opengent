import { screen, waitFor } from "@testing-library/react";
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

function setup() {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: {},
  } as never);
  const update = vi.spyOn(api.modelGatewayPolicies, "update").mockResolvedValue(POLICY);
  const onClose = vi.fn();
  renderWithQueryClient(
    <PolicyDialog
      tenant="acme"
      policy={POLICY}
      projects={[]}
      providers={[]}
      routeGroups={[]}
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
