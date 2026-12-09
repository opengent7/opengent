import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceCapabilitiesCard } from "~/features/instances/components/InstanceCapabilitiesCard";

type Instance = components["schemas"]["Instance"];

const INSTANCE: Instance = {
  id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_owner",
  name: "dev-box",
  state: "running",
  desired_state: "running",
  instance_class: "standard",
  resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  runtime_version_id: "rtv_1",
  status_reason: "",
  status_message: "",
  pinned: false,
  capability_sync_revision: 7,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
};

afterEach(() => {
  vi.restoreAllMocks();
});

it("renders nothing and does not query capabilities for non-owners", () => {
  const list = vi.spyOn(api.capabilities, "listInstance");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={client}>
      <InstanceCapabilitiesCard tenant="acme" instance={INSTANCE} isOwner={false} />
    </QueryClientProvider>,
  );
  expect(container.firstChild).toBeNull();
  expect(list).not.toHaveBeenCalled();
});

it("lists and toggles instance capabilities for the owner", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.capabilities, "listInstance").mockResolvedValue({
    managed_only: true,
    items: [
      {
        capability_type: "mcp",
        capability_id: "mcp_1",
        name: "github",
        source: "tenant",
        mode: "default",
        enabled: true,
        member_set: true,
        version: 3,
      },
    ],
  });
  const setInstance = vi.spyOn(api.capabilities, "setInstance").mockResolvedValue({
    managed_only: true,
    items: [
      {
        capability_type: "mcp",
        capability_id: "mcp_1",
        name: "github",
        source: "tenant",
        mode: "default",
        enabled: false,
        member_set: true,
        version: 3,
      },
    ],
  });

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <InstanceCapabilitiesCard tenant="acme" instance={INSTANCE} isOwner />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("github")).toBeVisible();
  expect(screen.getByText("仅托管条目")).toBeVisible();
  expect(screen.getByText("同步版 #7")).toBeVisible();

  await user.click(screen.getByRole("switch", { name: "切换能力 github 启停状态" }));
  await waitFor(() =>
    expect(setInstance).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { items: [{ capability_type: "mcp", capability_id: "mcp_1", enabled: false }] },
    }),
  );

  await user.click(screen.getByRole("button", { name: "恢复默认" }));
  await waitFor(() =>
    expect(setInstance).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { items: [{ capability_type: "mcp", capability_id: "mcp_1" }] },
    }),
  );
});
