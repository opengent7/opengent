import { fillInput } from "~/test/render";
import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { z } from "zod";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { configKeys } from "~/features/config/api";
import { ProjectCapabilitiesTab } from "~/features/projects/components/ProjectCapabilitiesTab";
import { ProjectDetailPage } from "~/features/projects/components/ProjectDetailPage";
import { ProjectLifecycleTab } from "~/features/projects/components/ProjectLifecycleTab";
import { PROJECT_TABS } from "~/features/projects/search";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const PROJECT: components["schemas"]["Project"] = {
  id: "prj_1",
  slug: "core",
  name: "Core",
  description: "Main project",
  status: "active",
  member_count: 1,
  instance_count: 0,
  model_key_issuers: "inherit",
  created_at: "2026-10-01T00:00:00Z",
};

beforeEach(() => {
  mocks.access.mockReturnValue(ACCESS);
  vi.spyOn(api.projects, "get").mockResolvedValue(PROJECT);
  vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    security_policy: {
      allow_model_virtual_keys: true,
      model_virtual_key_issuers: "all_members",
      model_gateway_default_models: {},
    },
  } as never);
  vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
    items: [
      { protocol: "anthropic", slug: "claude-sonnet-4-6", name: "Claude Sonnet" },
      { protocol: "responses", slug: "gpt-5.3-codex", name: "GPT 5.3 Codex" },
    ],
  } as never);
  vi.spyOn(api.quotas, "getProject").mockResolvedValue({
    limits: {},
    usage: {
      instances: 0,
      running_instances: 0,
      cpu_cores: 0,
      memory_gib: 0,
      storage_gib: 0,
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

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const list = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/projects",
    component: () => <div>project-list</div>,
  });
  const detail = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/projects/$projectId",
    validateSearch: z.object({ tab: z.enum(PROJECT_TABS).catch("overview").default("overview") }),
    component: function Detail() {
      const { tenantSlug, projectId } = detail.useParams();
      const { tab } = detail.useSearch();
      return (
        <ProjectDetailPage
          tenant={tenantSlug}
          projectId={projectId}
          tab={tab}
          instanceFilters={{}}
        />
      );
    },
  });
  const router = createRouter({
    routeTree: root.addChildren([list, detail]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/projects/prj_1"] }),
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

describe("ProjectDetailPage unsaved changes guard", () => {
  it("blocks tab switch and route exit while dirty, cancels cleanly, and allows discard", async () => {
    const user = userEvent.setup();
    const router = renderPage();
    const nameInput = await screen.findByLabelText("名称");
    expect(nameInput).toHaveValue("Core");

    await user.clear(nameInput);
    await fillInput(user, nameInput, "Core Renamed");

    await user.click(screen.getByRole("tab", { name: "成员" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(screen.getByLabelText("名称")).toHaveValue("Core Renamed");
    expect(router.state.location.search.tab).not.toBe("members");

    await user.click(screen.getByRole("tab", { name: "成员" }));
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(router.state.location.search.tab).toBe("members"));
  });

  it("clears dirty state after saving so switching tabs does not prompt", async () => {
    const user = userEvent.setup();
    const updated = { ...PROJECT, name: "Core Saved" };
    vi.spyOn(api.projects, "update").mockResolvedValue(updated);
    const getSpy = vi.spyOn(api.projects, "get").mockResolvedValue(PROJECT);

    const router = renderPage();
    const nameInput = await screen.findByLabelText("名称");
    await user.clear(nameInput);
    await fillInput(user, nameInput, "Core Saved");

    getSpy.mockResolvedValue(updated);
    const overviewForm = nameInput.closest("form")!;
    const saveBtn = within(overviewForm).getByRole("button", { name: "保存" });
    await user.click(saveBtn);
    await waitFor(() => expect(saveBtn).toBeDisabled());

    await user.click(screen.getByRole("tab", { name: "成员" }));
    await waitFor(() => expect(router.state.location.search.tab).toBe("members"));
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("unifies overview settings, model defaults, and model API key issuers into one save and removes model keys from the quota tab", async () => {
    const user = userEvent.setup();
    const updated = {
      ...PROJECT,
      name: "Core Unified",
      model_gateway_defaults: { claude_code: "claude-sonnet-4-6" },
      model_key_issuers: "project_admins" as const,
    };
    const updateSpy = vi.spyOn(api.projects, "update").mockResolvedValue(updated);
    const getSpy = vi.spyOn(api.projects, "get").mockResolvedValue(PROJECT);
    renderPage();

    const nameInput = await screen.findByLabelText("名称");
    const form = nameInput.closest("form")!;
    expect(screen.getAllByRole("button", { name: "保存" })).toHaveLength(1);
    expect(within(form).getByTestId("project-model-defaults")).toBeVisible();
    expect(within(form).getByTestId("project-model-keys")).toBeVisible();

    await user.clear(nameInput);
    await fillInput(user, nameInput, "Core Unified");

    const claudeSelect = within(form).getByRole("combobox", { name: "Claude Code（Anthropic）" });
    await user.click(claudeSelect);
    await user.click(
      await screen.findByRole("option", { name: "Claude Sonnet (claude-sonnet-4-6)" }),
    );

    const issuersSelect = within(form).getByRole("combobox", { name: "谁能签发" });
    await user.click(issuersSelect);
    await user.click(await screen.findByRole("option", { name: "只限项目管理员" }));

    getSpy.mockResolvedValue(updated);
    const saveBtn = within(form).getByRole("button", { name: "保存" });
    await user.click(saveBtn);
    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { project: "prj_1" },
        body: {
          name: "Core Unified",
          model_gateway_defaults: { claude_code: "claude-sonnet-4-6" },
          model_key_issuers: "project_admins",
        },
      }),
    );
    await waitFor(() => expect(saveBtn).toBeDisabled());

    await user.click(screen.getByRole("tab", { name: "配额与预算" }));
    expect(await screen.findByTestId("project-quota")).toBeVisible();
    expect(await screen.findByTestId("project-llm-budget")).toBeVisible();
    expect(screen.queryByTestId("project-model-keys")).toBeNull();
  });

  it("defers marketplace fetches in ProjectCapabilitiesTab until discover sections are expanded", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.capabilities, "listAssignments").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.skills, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.instructions, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.subagents, "list").mockResolvedValue({ items: [] } as never);
    const marketSpy = vi
      .spyOn(api.capabilities, "listMarketplace")
      .mockResolvedValue({ items: [], total: 0, source: "online", categories: [] } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ProjectCapabilitiesTab tenant="acme" project={PROJECT} />
      </QueryClientProvider>,
    );

    expect(await screen.findByTestId("project-discover-skills")).toBeVisible();
    expect(marketSpy).not.toHaveBeenCalled();

    await user.click(
      within(screen.getByTestId("project-discover-skills")).getByRole("button", {
        name: i18n.t("capabilities:discover.title.skill"),
      }),
    );
    await waitFor(() => expect(marketSpy).toHaveBeenCalledTimes(1));
  });

  it("narrows ProjectLifecycleTab save invalidation to the target project, tenant list, and dependent effective policies while isolating sibling projects", async () => {
    const user = userEvent.setup();
    const getSpy = vi.spyOn(api.lifecyclePolicies, "get").mockResolvedValue({
      id: "lp_1",
      level: "project",
      scope_id: "prj_1",
      settings: { idle_timeout_minutes: 30 },
      bounded: true,
      updated_at: "2026-10-01T00:00:00Z",
    } as never);
    const effectiveSpy = vi.spyOn(api.lifecyclePolicies, "getEffective").mockResolvedValue({
      values: { idle_timeout_minutes: 30 },
      sources: { idle_timeout_minutes: "project" },
    } as never);
    vi.spyOn(api.lifecyclePolicies, "set").mockResolvedValue({
      id: "lp_1",
      level: "project",
      scope_id: "prj_1",
      settings: { idle_timeout_minutes: 60 },
      bounded: true,
      updated_at: "2026-10-02T00:00:00Z",
    } as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const listKey = [...configKeys.lifecycle("acme"), "list"];
    const projectTargetEffectiveKey = configKeys.effective("acme", {
      project_id: "prj_1",
      target_id: "tgt_1",
    });
    const projectClassEffectiveKey = configKeys.effective("acme", {
      project_id: "prj_1",
      instance_class: "cls_1",
    });
    const instanceEffectiveKey = configKeys.effective("acme", { instance_id: "inst_1" });
    const otherProjectKey = [...configKeys.lifecycle("acme"), "project", "prj_other"];
    const otherEffectiveKey = configKeys.effective("acme", { project_id: "prj_other" });
    const otherProjectTargetKey = configKeys.effective("acme", {
      project_id: "prj_other",
      target_id: "tgt_1",
    });
    const targetOnlyEffectiveKey = configKeys.effective("acme", { target_id: "tgt_1" });
    client.setQueryData(listKey, { items: [] });
    client.setQueryData(projectTargetEffectiveKey, { values: {}, sources: {} });
    client.setQueryData(projectClassEffectiveKey, { values: {}, sources: {} });
    client.setQueryData(instanceEffectiveKey, { values: {}, sources: {} });
    client.setQueryData(otherProjectKey, { id: "lp_other", settings: {} });
    client.setQueryData(otherEffectiveKey, { values: {}, sources: {} });
    client.setQueryData(otherProjectTargetKey, { values: {}, sources: {} });
    client.setQueryData(targetOnlyEffectiveKey, { values: {}, sources: {} });

    render(
      <QueryClientProvider client={client}>
        <ProjectLifecycleTab tenant="acme" project={PROJECT} />
      </QueryClientProvider>,
    );

    const idleInput = await screen.findByRole("spinbutton", {
      name: i18n.t("config:lifecycle.fields.idle_timeout_minutes"),
    });
    await user.clear(idleInput);
    await fillInput(user, idleInput, "60");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(getSpy).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(effectiveSpy).toHaveBeenCalledTimes(2));
    expect(client.getQueryState(listKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(projectTargetEffectiveKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(projectClassEffectiveKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(instanceEffectiveKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(otherProjectKey)?.isInvalidated).toBe(false);
    expect(client.getQueryState(otherEffectiveKey)?.isInvalidated).toBe(false);
    expect(client.getQueryState(otherProjectTargetKey)?.isInvalidated).toBe(false);
    expect(client.getQueryState(targetOnlyEffectiveKey)?.isInvalidated).toBe(false);
  });
});
