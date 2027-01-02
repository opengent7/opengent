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
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { ProviderDialog } from "~/features/config/components/ProviderDialog";
import { ProvidersPage } from "~/features/config/components/ProvidersPage";
import { i18n } from "~/i18n";

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
}));

const tenantAdminAccess: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const OPENAI_PROVIDER: components["schemas"]["ModelProvider"] = {
  id: "mpr_openai",
  type: "openai",
  name: "OpenAI 1",
  base_url: "https://api.openai.com/v1",
  models: [{ slug: "gpt-6" }],
  secret_id: "sec_1",
  api_key_last4: "1234",
  allowed_project_ids: [],
  credential_mode: "substitute",
  created_at: "2026-12-04T08:00:00Z",
  updated_at: "2026-12-04T08:00:00Z",
};

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

function renderPage(opts: {
  instanceModelGateway?: boolean;
  providers?: components["schemas"]["ModelProvider"][];
  listProviders?: () => Promise<{ items: components["schemas"]["ModelProvider"][] }>;
}) {
  accessRef.current = tenantAdminAccess;
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    plan_id: "pln_default",
    default_locale: "zh-CN",
    default_timezone: "UTC",
    quota_overrides: {},
    quotas: {},
    branding: {},
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      ...(opts.instanceModelGateway === undefined
        ? {}
        : { instance_model_gateway: opts.instanceModelGateway }),
    },
    created_at: "2026-12-04T08:00:00Z",
  } as components["schemas"]["Tenant"]);
  if (opts.listProviders) {
    vi.spyOn(api.modelProviders, "list").mockImplementation(opts.listProviders);
  } else {
    vi.spyOn(api.modelProviders, "list").mockResolvedValue({ items: opts.providers ?? [] });
  }
  vi.spyOn(api.modelProviders, "getSettings").mockResolvedValue({
    auto_test: false,
    auto_test_interval_minutes: 60,
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-providers",
    component: () => <ProvidersPage tenant="acme" />,
  });
  const gateway = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-gateway",
    component: () => <div>gateway</div>,
  });
  const routeGroups = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/route-groups",
    component: () => <div>route-groups</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([page, gateway, routeGroups]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/config/model-providers"] }),
  });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("config/ProvidersPage legacy notices", () => {
  it("hides legacy auto-test card only after both queries succeed with gateway on and 0 legacy providers", async () => {
    let resolveProviders!: (v: { items: components["schemas"]["ModelProvider"][] }) => void;
    const providersPromise = new Promise<{ items: components["schemas"]["ModelProvider"][] }>(
      (resolve) => {
        resolveProviders = resolve;
      },
    );
    renderPage({ instanceModelGateway: true, listProviders: () => providersPromise });

    expect(await screen.findByText(i18n.t("visibilitySwitches:providerTests.title"))).toBeVisible();

    resolveProviders({ items: [] });
    await waitFor(() =>
      expect(screen.queryByText(i18n.t("visibilitySwitches:providerTests.title"))).toBeNull(),
    );
  });

  it("keeps legacy auto-test card visible when the providers list fails to load", async () => {
    renderPage({
      instanceModelGateway: true,
      listProviders: () => Promise.reject(new Error("boom")),
    });
    expect(await screen.findByText(i18n.t("visibilitySwitches:providerTests.title"))).toBeVisible();
  });

  it("requires a fresh API key when changing legacy provider destination, while allowing same-origin path tweaks (D-150)", async () => {
    const user = userEvent.setup();
    accessRef.current = tenantAdminAccess;
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    const update = vi
      .spyOn(api.modelProviders, "update")
      .mockResolvedValue({ ...OPENAI_PROVIDER, type: "anthropic" });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ProviderDialog
          tenant="acme"
          initial={OPENAI_PROVIDER}
          usedTypes={["openai"]}
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    );
    const dialog = within(await screen.findByRole("dialog"));
    const anthropicBtn = dialog.getByRole("button", { name: "Anthropic" });
    expect(anthropicBtn).toBeEnabled();
    await user.click(anthropicBtn);

    const urlInput = dialog.getByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://relay.example.com/anthropic");

    const saveBtn = dialog.getByRole("button", { name: "保存" });
    expect(saveBtn).toBeDisabled();
    expect(dialog.getByText(/服务地址已变更/)).toBeInTheDocument();

    const keyInput = dialog.getByLabelText("API Key");
    expect(keyInput).toHaveAttribute("placeholder", "输入新 API Key（原 ****1234）");
    await fillInput(user, keyInput, "   ");
    expect(saveBtn).toBeDisabled();

    await user.clear(keyInput);
    await fillInput(user, keyInput, "  sk-new-relay-key-9999  ");
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0]).toEqual({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: OPENAI_PROVIDER.id },
      body: expect.objectContaining({
        type: "anthropic",
        base_url: "https://relay.example.com/anthropic",
        api_key: "sk-new-relay-key-9999",
      }),
    });
  });

  it("skips tenantProjectsQuery when providers have empty allowed_project_ids and paginates >30 models in ProviderDialog", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    renderPage({
      instanceModelGateway: false,
      listProviders: () =>
        Promise.resolve({ items: [{ ...OPENAI_PROVIDER, allowed_project_ids: [] }] }),
    });
    expect(await screen.findByText("OpenAI 1")).toBeVisible();
    await new Promise((r) => setTimeout(r, 30));
    expect(listProjects).toHaveBeenCalledTimes(0);

    const manyModels = Array.from({ length: 45 }, (_, i) => ({
      slug: `model-${String(i).padStart(3, "0")}`,
      name: `Model ${String(i).padStart(3, "0")}`,
    }));
    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ProviderDialog
          tenant="acme"
          initial={{ ...OPENAI_PROVIDER, models: manyModels }}
          usedTypes={["openai"]}
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByDisplayValue("model-000")).toBeVisible();
    expect(dialog.queryByDisplayValue("model-025")).toBeNull();
    await user.click(dialog.getByRole("button", { name: "下一页" }));
    expect(await dialog.findByDisplayValue("model-020")).toBeVisible();
    expect(dialog.queryByDisplayValue("model-000")).toBeNull();
  });
});
