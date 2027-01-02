import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, setCurrentTenant } from "~/api/client";
import { settingsKeys } from "~/features/settings/api";
import { OtlpExportersCard } from "~/features/settings/components/OtlpExportersCard";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

type OtlpExporter = components["schemas"]["TenantOtlpExporter"];

const EXPORTER_A: OtlpExporter = {
  id: "otlp_a",
  name: "Tenant A Collector",
  endpoint: "https://otlp-a.example.com/v1",
  protocol: "http/json",
  enabled: true,
  export_traces: true,
  export_metrics: true,
  include_bodies: false,
  header_names: [],
  created_by: "usr_1",
  created_at: "2026-10-20T08:00:00Z",
  updated_at: "2026-10-20T08:00:00Z",
};

const EXPORTER_B: OtlpExporter = {
  ...EXPORTER_A,
  id: "otlp_b",
  name: "Tenant B Collector",
  endpoint: "https://otlp-b.example.com/v1",
};

afterEach(() => {
  setCurrentTenant(undefined);
  vi.restoreAllMocks();
});

describe("OtlpExportersCard", () => {
  it("binds explicit tenant headers across fast A->B switching, delayed A response, and mutations", async () => {
    let resolveTenantA!: (v: { items: OtlpExporter[] }) => void;
    let signalA: AbortSignal | undefined;
    setCurrentTenant("tenant-a");

    const listExporters = vi.spyOn(api.tenants, "listOtlpExporters").mockImplementation((args) => {
      if (args?.headers?.["X-OpenGent-Tenant"] === "tenant-a") {
        signalA = args?.signal;
        return new Promise((resolve) => {
          resolveTenantA = resolve;
        });
      }
      return Promise.resolve({ items: [EXPORTER_B] });
    });
    const probe = vi
      .spyOn(api.tenants, "testOtlpExporter")
      .mockResolvedValue({ ok: true, latency_ms: 15, status_code: 200 });
    const remove = vi.spyOn(api.tenants, "deleteOtlpExporter").mockResolvedValue(undefined);
    const update = vi.spyOn(api.tenants, "updateOtlpExporter").mockResolvedValue(EXPORTER_B);
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_b",
      slug: "tenant-b",
      name: "Tenant B",
      status: "active",
      security_policy: {},
    } as never);

    const user = userEvent.setup();
    const { rerender, queryClient } = renderWithQueryClient(
      <OtlpExportersCard tenant="tenant-a" />,
    );

    rerender(<OtlpExportersCard tenant="tenant-b" />);
    expect(await screen.findByText("Tenant B Collector")).toBeVisible();
    expect(signalA?.aborted).toBe(true);

    resolveTenantA({ items: [EXPORTER_A] });
    await Promise.resolve();
    expect(queryClient.getQueryData(settingsKeys.otlpExporters("tenant-b"))).toEqual({
      items: [EXPORTER_B],
    });
    expect(screen.getByText("Tenant B Collector")).toBeVisible();
    expect(screen.queryByText("Tenant A Collector")).toBeNull();
    expect(listExporters).toHaveBeenCalledWith(
      expect.objectContaining({ headers: { "X-OpenGent-Tenant": "tenant-a" } }),
    );
    expect(listExporters).toHaveBeenCalledWith(
      expect.objectContaining({ headers: { "X-OpenGent-Tenant": "tenant-b" } }),
    );

    setCurrentTenant("tenant-stale");
    await user.click(screen.getByRole("button", { name: i18n.t("settings:otlp.test") }));
    await waitFor(() => {
      expect(probe).toHaveBeenCalledWith({
        path: { exporter: "otlp_b" },
        headers: { "X-OpenGent-Tenant": "tenant-b" },
      });
    });

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.edit") }));
    const nameInput = await screen.findByLabelText(i18n.t("settings:otlp.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "Tenant B Updated");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() => {
      expect(update).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { exporter: "otlp_b" },
          headers: { "X-OpenGent-Tenant": "tenant-b" },
        }),
      );
    });

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.delete") }));
    const confirmDeleteButtons = screen.getAllByRole("button", {
      name: i18n.t("common:actions.delete"),
    });
    await user.click(confirmDeleteButtons.at(-1)!);
    await waitFor(() => {
      expect(remove).toHaveBeenCalledWith({
        path: { exporter: "otlp_b" },
        headers: { "X-OpenGent-Tenant": "tenant-b" },
      });
    });
  });

  it("auto-clears blank headers on endpoint origin change without blocking save", async () => {
    const exporterWithHeaders: OtlpExporter = {
      ...EXPORTER_A,
      header_names: ["Authorization"],
    };
    vi.spyOn(api.tenants, "listOtlpExporters").mockResolvedValue({ items: [exporterWithHeaders] });
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_a",
      slug: "tenant-a",
      name: "Tenant A",
      status: "active",
      security_policy: {},
    } as never);
    const updateSpy = vi.spyOn(api.tenants, "updateOtlpExporter").mockResolvedValue({
      ...exporterWithHeaders,
      endpoint: "https://new-collector.example.org/v1",
      header_names: [],
    });
    const user = userEvent.setup();

    renderWithQueryClient(<OtlpExportersCard tenant="tenant-a" />);
    expect(await screen.findByText("Tenant A Collector")).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.edit") }));
    const endpoint = await screen.findByLabelText(i18n.t("settings:otlp.endpoint"));
    await user.clear(endpoint);
    await fillInput(user, endpoint, "https://new-collector.example.org/v1");

    expect(await screen.findByText(i18n.t("settings:otlp.headersOriginChangeHint"))).toBeVisible();
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { exporter: "otlp_a" },
        body: expect.objectContaining({
          endpoint: "https://new-collector.example.org/v1",
          headers: {},
        }),
      }),
    );
  });

  it("virtualizes large OTLP exporter lists with spacer rows", async () => {
    const many: OtlpExporter[] = Array.from({ length: 120 }, (_, idx) => ({
      ...EXPORTER_A,
      id: `otlp_${idx}`,
      name: `Collector ${String(idx).padStart(3, "0")}`,
      endpoint: `https://otlp-${idx}.example.com/v1`,
    }));
    vi.spyOn(api.tenants, "listOtlpExporters").mockResolvedValue({ items: many });

    const { container } = renderWithQueryClient(<OtlpExportersCard tenant="tenant-a" />);
    expect(await screen.findByText("Collector 000")).toBeVisible();
    expect(container.querySelectorAll("tbody tr").length).toBeLessThan(40);
    expect(container.querySelectorAll('tbody tr[data-slot="table-spacer"]').length).toBeGreaterThan(
      0,
    );
  });

  it("rebinds virtual scroll listener after error recovery on >50 OTLP exporters", async () => {
    const many: OtlpExporter[] = Array.from({ length: 120 }, (_, idx) => ({
      ...EXPORTER_A,
      id: `otlp_err_${idx}`,
      name: `Collector ${String(idx).padStart(3, "0")}`,
      endpoint: `https://otlp-${idx}.example.com/v1`,
    }));
    const listExporters = vi
      .spyOn(api.tenants, "listOtlpExporters")
      .mockResolvedValueOnce({ items: many })
      .mockRejectedValueOnce(new Error("transient outage"))
      .mockResolvedValueOnce({ items: many });

    const user = userEvent.setup();
    const { container, queryClient } = renderWithQueryClient(
      <OtlpExportersCard tenant="tenant-a" />,
    );
    expect(await screen.findByText("Collector 000")).toBeVisible();

    await queryClient.refetchQueries({ queryKey: settingsKeys.otlpExporters("tenant-a") });
    const retryBtn = await screen.findByRole("button", { name: i18n.t("common:actions.retry") });
    await user.click(retryBtn);

    expect(await screen.findByText("Collector 000")).toBeVisible();
    expect(listExporters).toHaveBeenCalledTimes(3);

    const scroller = container.querySelector<HTMLDivElement>('[data-slot="table-container"]')!;
    scroller.scrollTop = 120 * 56;
    fireEvent.scroll(scroller);
    expect(await screen.findByText("Collector 119")).toBeVisible();
  });

  it("requires at least one signal (traces or metrics) and mutes includeBodies when platform locks it", async () => {
    vi.spyOn(api.tenants, "listOtlpExporters").mockResolvedValue({ items: [] });
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_a",
      slug: "tenant-a",
      name: "Tenant A",
      status: "active",
      security_policy: {},
    } as never);
    const user = userEvent.setup();

    renderWithQueryClient(<OtlpExportersCard tenant="tenant-a" />);
    await user.click(await screen.findByRole("button", { name: i18n.t("settings:otlp.create") }));

    await fillInput(user, screen.getByLabelText(i18n.t("settings:otlp.name")), "Main OTLP");
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("settings:otlp.endpoint")),
      "https://otlp.example.com/v1",
    );

    expect(screen.getByTestId("otlp-bodies-locked-note")).toBeVisible();
    expect(
      screen.queryByRole("switch", { name: i18n.t("settings:otlp.includeBodies") }),
    ).toBeNull();

    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeEnabled();

    await user.click(screen.getByRole("switch", { name: i18n.t("settings:otlp.exportTraces") }));
    await user.click(screen.getByRole("switch", { name: i18n.t("settings:otlp.exportMetrics") }));

    expect(screen.getByText(i18n.t("settings:otlp.signalsRequired"))).toBeVisible();
    expect(saveBtn).toBeDisabled();
  });
});
