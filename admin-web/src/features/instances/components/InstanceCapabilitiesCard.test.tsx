import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { instanceKeys } from "~/features/instances/api";
import { InstanceCapabilitiesCard } from "~/features/instances/components/InstanceCapabilitiesCard";
import { i18n } from "~/i18n";

type Instance = components["schemas"]["Instance"];
type InstanceCapability = components["schemas"]["InstanceCapability"];

function makeCapabilities(count: number): InstanceCapability[] {
  return Array.from({ length: count }, (_, i) => ({
    capability_type: "skill",
    capability_id: `sk_${i}`,
    name: `skill-${String(i).padStart(4, "0")}`,
    source: "tenant",
    mode: "optional",
    enabled: i % 2 === 0,
    member_set: i === 499,
    version: 1,
  }));
}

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
  expect(screen.getByText("仅组织下发")).toBeVisible();
  expect(screen.getByText("同步版 #7")).toBeVisible();

  await user.click(screen.getByRole("switch", { name: "启用或停用能力 github" }));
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

it.each([
  { count: 0, expectSearch: false, initialRows: 0, expectShowMore: false },
  { count: 20, expectSearch: false, initialRows: 20, expectShowMore: false },
  { count: 50, expectSearch: true, initialRows: 50, expectShowMore: false },
  { count: 51, expectSearch: true, initialRows: 50, expectShowMore: true },
  { count: 500, expectSearch: true, initialRows: 50, expectShowMore: true },
])(
  "handles $count capabilities with progressive batching and conditional search",
  async ({ count, expectSearch, initialRows, expectShowMore }) => {
    const items = makeCapabilities(count);
    vi.spyOn(api.capabilities, "listInstance").mockResolvedValue({
      managed_only: false,
      items,
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={client}>
        <InstanceCapabilitiesCard tenant="acme" instance={INSTANCE} isOwner />
      </QueryClientProvider>,
    );

    if (count === 0) {
      expect(await screen.findByText(i18n.t("instances:capabilities.empty"))).toBeVisible();
    } else {
      expect(await screen.findByText("skill-0000")).toBeVisible();
    }

    expect(container.querySelectorAll("li")).toHaveLength(initialRows);
    const search = screen.queryByLabelText(i18n.t("instances:capabilities.searchPlaceholder"));
    expect(Boolean(search)).toBe(expectSearch);
    const showMore = screen.queryByRole("button", { name: i18n.t("common:actions.showMore") });
    expect(Boolean(showMore)).toBe(expectShowMore);
  },
);

it("paginates via Show more, filters 500 capabilities by search, and toggles filtered items accurately", async () => {
  const user = userEvent.setup();
  const items = makeCapabilities(500);
  vi.spyOn(api.capabilities, "listInstance").mockResolvedValue({
    managed_only: false,
    items,
  });
  const setInstance = vi.spyOn(api.capabilities, "setInstance").mockResolvedValue({
    managed_only: false,
    items,
  });

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={client}>
      <InstanceCapabilitiesCard tenant="acme" instance={INSTANCE} isOwner />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("skill-0000")).toBeVisible();
  expect(container.querySelectorAll("li")).toHaveLength(50);

  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
  expect(container.querySelectorAll("li")).toHaveLength(100);
  expect(screen.getByText("skill-0099")).toBeVisible();

  const searchInput = screen.getByLabelText(i18n.t("instances:capabilities.searchPlaceholder"));
  await fillInput(user, searchInput, "skill-0499");
  expect(await screen.findByText("skill-0499")).toBeVisible();
  expect(container.querySelectorAll("li")).toHaveLength(1);

  await user.click(
    screen.getByRole("switch", {
      name: i18n.t("instances:capabilities.toggle", { name: "skill-0499" }),
    }),
  );
  await waitFor(() =>
    expect(setInstance).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { items: [{ capability_type: "skill", capability_id: "sk_499", enabled: true }] },
    }),
  );

  await user.clear(searchInput);
  await fillInput(user, searchInput, "no-such-capability");
  expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();
  await user.click(screen.getAllByRole("button", { name: i18n.t("common:actions.clear") }).at(-1)!);
  expect(await screen.findByText("skill-0000")).toBeVisible();
  expect(container.querySelectorAll("li")).toHaveLength(50);
});

it("invalidates instance detail with exact:true on capability toggle without fanning out to sibling sub-queries", async () => {
  vi.spyOn(api.capabilities, "listInstance").mockResolvedValue({
    managed_only: false,
    items: makeCapabilities(1),
  });
  vi.spyOn(api.capabilities, "setInstance").mockResolvedValue({
    managed_only: false,
    items: [{ ...makeCapabilities(1)[0]!, enabled: false }],
  });

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const detailKey = instanceKeys.detail("acme", INSTANCE.id);
  const snapshotsKey = [...detailKey, "snapshots"] as const;
  client.setQueryData(detailKey, INSTANCE);
  client.setQueryData(snapshotsKey, { pages: [] });

  const user = userEvent.setup();
  render(
    <QueryClientProvider client={client}>
      <InstanceCapabilitiesCard tenant="acme" instance={INSTANCE} isOwner />
    </QueryClientProvider>,
  );

  const toggle = await screen.findByRole("switch");
  await user.click(toggle);

  await waitFor(() => expect(client.getQueryState(detailKey)?.isInvalidated).toBe(true));
  expect(client.getQueryState(snapshotsKey)?.isInvalidated).toBe(false);
  client.clear();
});
