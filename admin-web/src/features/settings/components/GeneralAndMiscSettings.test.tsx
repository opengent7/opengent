import "~/i18n";
import { fillInput } from "~/test/render";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { BrandingFields } from "~/features/settings/components/BrandingFields";
import { GeneralCard } from "~/features/settings/components/GeneralCard";
import { SelfServicePlansCard } from "~/features/settings/components/SelfServicePlansCard";
import { advanceSessionEpoch } from "~/features/auth/session";
import { TenantExportCard } from "~/features/settings/components/TenantExportCard";
import { TenantSettingsPage } from "~/features/settings/components/TenantSettingsPage";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  access: vi.fn<() => TenantAccess>(),
  me: vi.fn(),
}));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
  useRouter: () => ({ navigate: mocks.navigate, invalidate: vi.fn() }),
}));
vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: mocks.access,
  useMe: mocks.me,
}));

const BASE_TENANT: components["schemas"]["Tenant"] = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_starter",
  default_locale: "zh-CN",
  default_timezone: "UTC",
  quota_overrides: {},
  quotas: {},
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
  created_at: "2026-10-01T00:00:00Z",
};

function wrap(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("GeneralCard (merged general + maintenance window)", () => {
  it("validates name and maintenance days, shows presets & end-time preview, and saves both in one PATCH", async () => {
    mocks.me.mockReturnValue({ user: { timezone: "UTC" } });
    const updateSpy = vi.spyOn(api.tenants, "update").mockResolvedValue({
      ...BASE_TENANT,
      name: "Acme Corp",
      maintenance_window: { days: [0, 6], start: "23:30", duration_minutes: 120 },
    });
    const user = userEvent.setup();

    wrap(<GeneralCard tenant={BASE_TENANT} />);

    const nameInput = screen.getByLabelText(i18n.t("settings:general.name"));
    await user.clear(nameInput);
    expect(screen.getByText(i18n.t("settings:general.nameRequired"))).toBeVisible();
    await fillInput(user, nameInput, "Acme Corp");

    expect(
      screen.getByRole("button", {
        name: `${i18n.t("common:actions.copy")} ${i18n.t("settings:general.slug")}`,
      }),
    ).toBeVisible();

    await user.click(screen.getByRole("switch", { name: i18n.t("settings:maintenance.enabled") }));
    expect(screen.getByText(i18n.t("settings:maintenance.invalidDays"))).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled();

    await user.click(
      screen.getByRole("button", { name: i18n.t("settings:maintenance.weekdays.0") }),
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("settings:maintenance.weekdays.6") }),
    );
    const startInput = screen.getByLabelText(i18n.t("settings:maintenance.start"));
    await user.clear(startInput);
    await fillInput(user, startInput, "23:30");
    await user.click(
      screen.getByRole("button", { name: i18n.t("settings:maintenance.durationPresets.120") }),
    );
    expect(screen.getByTestId("maintenance-window-preview")).toHaveTextContent(
      i18n.t("settings:maintenance.endTimePreviewNextDay", {
        start: "23:30",
        end: "01:30",
        tz: "UTC",
      }),
    );

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: {
        name: "Acme Corp",
        default_locale: "zh-CN",
        default_timezone: "UTC",
        maintenance_window: { days: [0, 6], start: "23:30", duration_minutes: 120 },
      },
    });
  });
});

describe("TenantSettingsPage dirty tab switch guard", () => {
  it("prompts ConfirmDialog before discarding unsaved edits when switching tabs", async () => {
    mocks.navigate.mockReset();
    mocks.me.mockReturnValue({ user: { timezone: "UTC" } });
    mocks.access.mockReturnValue({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    });
    vi.spyOn(api.tenants, "get").mockResolvedValue(BASE_TENANT);
    const user = userEvent.setup();

    wrap(<TenantSettingsPage tenant="acme" tab="general" />);

    const nameInput = await screen.findByLabelText(i18n.t("settings:general.name"));
    await fillInput(user, nameInput, " Edited");

    await user.click(screen.getByRole("tab", { name: i18n.t("settings:tabs.branding") }));
    expect(await screen.findByText(i18n.t("common:unsavedChanges.title"))).toBeVisible();
    expect(mocks.navigate).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("common:unsavedChanges.discard") }));
    await waitFor(() =>
      expect(mocks.navigate).toHaveBeenCalledWith({
        search: { tab: "branding" },
        replace: true,
      }),
    );
  });
});

describe("SelfServicePlansCard", () => {
  it("displays plan quotas, capability flags, and current plan badge", async () => {
    mocks.access.mockReturnValue({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    });
    vi.spyOn(api.tenants, "listAvailablePlans").mockResolvedValue({
      items: [
        {
          id: "pln_starter",
          key: "starter",
          name: "Starter",
          is_default: true,
          default_quotas: { instances: 5, cpu_cores: 8, memory_gib: 16, storage_gib: 100 },
          max_projects: 3,
          allow_saas_sandbox: false,
          allow_relay: false,
        },
        {
          id: "pln_pro",
          key: "pro",
          name: "Pro",
          is_default: false,
          default_quotas: { instances: 50, cpu_cores: 64, memory_gib: 256, storage_gib: 1000 },
          max_projects: 20,
          allow_saas_sandbox: true,
          allow_relay: true,
        },
      ],
    });

    wrap(<SelfServicePlansCard tenant={BASE_TENANT} />);

    const proCard = await screen.findByTestId("self-service-plan-pln_pro");
    expect(proCard).toHaveTextContent("50");
    expect(proCard).toHaveTextContent("64 vCPU");
    expect(proCard).toHaveTextContent("256 GiB");
    expect(proCard).toHaveTextContent("1,000 GiB");
    expect(proCard).toHaveTextContent(i18n.t("settings:selfService.features.saasSandbox"));
    expect(proCard).toHaveTextContent(i18n.t("settings:selfService.features.relay"));

    const starterCard = screen.getByTestId("self-service-plan-pln_starter");
    expect(starterCard).toHaveTextContent(i18n.t("settings:selfService.current"));
  });
});

describe("BrandingFields", () => {
  it("shows FieldError for invalid hex color and avoids #000000 when unset", async () => {
    function Harness() {
      const [branding, setBranding] = useState<components["schemas"]["Branding"]>({});
      return (
        <BrandingFields
          value={branding}
          onChange={setBranding}
          fallbackName="Acme"
          upload={async () => ({ id: "ast_1" })}
        />
      );
    }
    const user = userEvent.setup();
    render(<Harness />);

    const picker = screen.getByLabelText(i18n.t("settings:branding.pickColor"));
    expect(picker).not.toHaveValue("#000000");

    const colorInput = screen.getByLabelText(i18n.t("settings:branding.primaryColor"));
    await fillInput(user, colorInput, "not-hex");
    expect(screen.getByText(i18n.t("settings:branding.colorInvalid"))).toBeVisible();
  });
});

describe("TenantExportCard", () => {
  it("renders CardDescription, hides date inputs in default 90d mode, and exports single-day inclusive end date", async () => {
    const rawGet = vi.spyOn(api.raw, "GET").mockResolvedValue({
      data: new Blob(["zip"]),
      error: undefined,
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:test");
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const user = userEvent.setup();

    wrap(<TenantExportCard tenant="acme" />);

    expect(screen.getByText(i18n.t("settings:export.description"))).toBeVisible();
    expect(screen.queryByLabelText(i18n.t("settings:export.from"))).toBeNull();

    await user.click(screen.getByRole("button", { name: i18n.t("settings:export.modeCustom") }));
    const fromInput = screen.getByLabelText(i18n.t("settings:export.from"));
    const toInput = screen.getByLabelText(i18n.t("settings:export.to"));
    await fillInput(user, fromInput, "2026-10-15");
    await fillInput(user, toInput, "2026-10-15");

    const downloadBtn = screen.getByRole("button", { name: i18n.t("settings:export.download") });
    expect(downloadBtn).toBeEnabled();
    await user.click(downloadBtn);

    await waitFor(() =>
      expect(rawGet).toHaveBeenCalledWith(
        "/tenants/{tenant}/export",
        expect.objectContaining({
          params: {
            path: { tenant: "acme" },
            query: {
              from: "2026-10-15T00:00:00.000Z",
              to: "2026-10-16T00:00:00.000Z",
            },
          },
          signal: expect.any(AbortSignal),
        }),
      ),
    );
  });

  it("aborts in-flight export on unmount and never triggers saveDownload after unmount or logout", async () => {
    let capturedSignal: AbortSignal | undefined;
    let resolveExport!: (value: { data: Blob; error: undefined; response: Response }) => void;
    vi.spyOn(api.raw, "GET").mockImplementation(((
      _path: unknown,
      opts?: { signal?: AbortSignal },
    ) => {
      capturedSignal = opts?.signal;
      return new Promise((resolve) => {
        resolveExport = resolve;
      });
    }) as never);
    const createObjectURL = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:leaked");
    const revokeObjectURL = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const user = userEvent.setup();

    const first = wrap(<TenantExportCard tenant="acme" />);
    await user.click(screen.getByRole("button", { name: i18n.t("settings:export.download") }));
    await waitFor(() => expect(capturedSignal).toBeDefined());
    expect(capturedSignal?.aborted).toBe(false);

    first.unmount();
    expect(capturedSignal?.aborted).toBe(true);
    resolveExport({
      data: new Blob(["secret-zip"]),
      error: undefined,
      response: new Response(null, { status: 200 }),
    });
    await new Promise((r) => setTimeout(r, 20));
    expect(createObjectURL).not.toHaveBeenCalled();

    capturedSignal = undefined;
    const second = wrap(<TenantExportCard tenant="acme" />);
    await user.click(screen.getByRole("button", { name: i18n.t("settings:export.download") }));
    await waitFor(() => expect(capturedSignal).toBeDefined());
    advanceSessionEpoch();
    resolveExport({
      data: new Blob(["post-logout-zip"]),
      error: undefined,
      response: new Response(null, { status: 200 }),
    });
    await new Promise((r) => setTimeout(r, 20));
    expect(createObjectURL).not.toHaveBeenCalled();
    expect(revokeObjectURL).not.toHaveBeenCalled();
    second.unmount();
  });

  it("blocks tenant-A export from downloading under tenant-B after rerender and drops superseded requests", async () => {
    type DeferredExport = {
      tenant: string;
      signal: AbortSignal | undefined;
      resolve: (value: { data: Blob; error: undefined; response: Response }) => void;
    };
    const pending: DeferredExport[] = [];
    vi.spyOn(api.raw, "GET").mockImplementation(((
      _path: unknown,
      opts?: { params?: { path?: { tenant?: string } }; signal?: AbortSignal },
    ) => {
      return new Promise((resolve) => {
        pending.push({
          tenant: opts?.params?.path?.tenant ?? "",
          signal: opts?.signal,
          resolve,
        });
      });
    }) as never);
    const createdBlobs: Blob[] = [];
    const createObjectURL = vi
      .spyOn(URL, "createObjectURL")
      .mockImplementation((blob: Blob | MediaSource) => {
        createdBlobs.push(blob as Blob);
        return `blob:test-${createdBlobs.length}`;
      });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const user = userEvent.setup();

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={qc}>
        <TenantExportCard tenant="acme" />
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole("button", { name: i18n.t("settings:export.download") }));
    await waitFor(() => expect(pending).toHaveLength(1));
    expect(pending[0]?.tenant).toBe("acme");

    view.rerender(
      <QueryClientProvider client={qc}>
        <TenantExportCard tenant="globex" />
      </QueryClientProvider>,
    );
    expect(pending[0]?.signal?.aborted).toBe(true);

    pending[0]?.resolve({
      data: new Blob(["acme-secret-zip"]),
      error: undefined,
      response: new Response(null, { status: 200 }),
    });
    await new Promise((r) => setTimeout(r, 20));
    expect(createObjectURL).not.toHaveBeenCalled();

    view.rerender(
      <QueryClientProvider client={qc}>
        <TenantExportCard tenant="acme" />
      </QueryClientProvider>,
    );
    const acmeBtn = screen.getByRole("button", { name: i18n.t("settings:export.download") });
    fireEvent.click(acmeBtn);
    fireEvent.click(acmeBtn);
    await waitFor(() => expect(pending).toHaveLength(3));
    expect(pending[1]?.signal?.aborted).toBe(true);
    expect(pending[2]?.signal?.aborted).toBe(false);

    pending[1]?.resolve({
      data: new Blob(["stale-acme-v1"]),
      error: undefined,
      response: new Response(null, { status: 200 }),
    });
    await new Promise((r) => setTimeout(r, 20));
    expect(createObjectURL).not.toHaveBeenCalled();

    pending[2]?.resolve({
      data: new Blob(["latest-acme-v2"]),
      error: undefined,
      response: new Response(null, { status: 200 }),
    });
    await waitFor(() => expect(createObjectURL).toHaveBeenCalledTimes(1));
    expect(await createdBlobs[0]?.text()).toBe("latest-acme-v2");
    view.unmount();
  });
});
