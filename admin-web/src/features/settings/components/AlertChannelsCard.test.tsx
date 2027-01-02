import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, setCurrentTenant } from "~/api/client";
import { settingsKeys } from "~/features/settings/api";
import { AlertChannelsCard } from "~/features/settings/components/AlertChannelsCard";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

type AlertChannel = components["schemas"]["AlertChannel"];

const CHANNELS: AlertChannel[] = [
  {
    id: "ac_1",
    name: "Ops Slack",
    channel_type: "slack",
    enabled: true,
    events: [],
    url_host: "hooks.slack.com",
    has_secret: false,
    header_names: [],
    recipients: [],
    created_by: "usr_1",
    created_at: "2026-10-20T08:00:00Z",
    updated_at: "2026-10-20T08:00:00Z",
  },
  {
    id: "ac_2",
    name: "Finance Mail",
    channel_type: "email",
    enabled: true,
    events: [],
    has_secret: false,
    header_names: [],
    recipients: ["billing@example.com"],
    created_by: "usr_1",
    created_at: "2026-10-20T08:00:00Z",
    updated_at: "2026-10-20T08:00:00Z",
  },
];

afterEach(() => {
  setCurrentTenant(undefined);
  vi.restoreAllMocks();
});

describe("AlertChannelsCard", () => {
  it("filters alert channels by search query and type and resets cleanly", async () => {
    vi.spyOn(api.tenants, "listAlertChannels").mockResolvedValue({ items: CHANNELS });
    vi.spyOn(api.tenants, "listAlertDeliveries").mockResolvedValue({ items: [] });
    const user = userEvent.setup();

    renderWithQueryClient(<AlertChannelsCard tenant="acme" />);
    expect(await screen.findByText("Ops Slack")).toBeVisible();
    expect(screen.getByText("Finance Mail")).toBeVisible();

    await user.click(screen.getByRole("combobox", { name: i18n.t("settings:alerts.type") }));
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:alerts.types.email") }),
    );
    expect(screen.queryByText("Ops Slack")).toBeNull();
    expect(screen.getByText("Finance Mail")).toBeVisible();

    const search = screen.getByRole("textbox", {
      name: i18n.t("settings:alerts.searchPlaceholder"),
    });
    await fillInput(user, search, "nonexistent");
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();

    const resets = screen.getAllByRole("button", { name: i18n.t("common:actions.resetFilters") });
    await user.click(resets.at(-1)!);
    expect(screen.getByText("Ops Slack")).toBeVisible();
    expect(screen.getByText("Finance Mail")).toBeVisible();
  });

  it("isolates tenant headers across fast A->B switching, delayed A response, and mutations", async () => {
    let resolveTenantA!: (v: { items: AlertChannel[] }) => void;
    let signalA: AbortSignal | undefined;
    const tenantAChannel: AlertChannel = { ...CHANNELS[0]!, id: "ac_a", name: "Tenant A Slack" };
    const tenantBChannel: AlertChannel = { ...CHANNELS[0]!, id: "ac_b", name: "Tenant B Slack" };

    setCurrentTenant("tenant-a");
    const listChannels = vi.spyOn(api.tenants, "listAlertChannels").mockImplementation((args) => {
      const tenantHeader = args?.headers?.["X-OpenGent-Tenant"];
      if (tenantHeader === "tenant-a") {
        signalA = args?.signal;
        return new Promise((resolve) => {
          resolveTenantA = resolve;
        });
      }
      return Promise.resolve({ items: [tenantBChannel] });
    });
    const listDeliveries = vi.spyOn(api.tenants, "listAlertDeliveries").mockResolvedValue({
      items: [],
    });
    const testChannel = vi
      .spyOn(api.tenants, "testAlertChannel")
      .mockResolvedValue({ ok: true, latency_ms: 12, status_code: 200 });
    const deleteChannel = vi.spyOn(api.tenants, "deleteAlertChannel").mockResolvedValue(undefined);
    const createChannel = vi
      .spyOn(api.tenants, "createAlertChannel")
      .mockResolvedValue(tenantBChannel);

    const user = userEvent.setup();
    const { rerender, queryClient } = renderWithQueryClient(
      <AlertChannelsCard tenant="tenant-a" />,
    );

    rerender(<AlertChannelsCard tenant="tenant-b" />);
    expect(await screen.findByText("Tenant B Slack")).toBeVisible();
    expect(signalA?.aborted).toBe(true);

    resolveTenantA({ items: [tenantAChannel] });
    await Promise.resolve();
    expect(queryClient.getQueryData(settingsKeys.alertChannels("tenant-b"))).toEqual({
      items: [tenantBChannel],
    });
    expect(screen.getByText("Tenant B Slack")).toBeVisible();
    expect(screen.queryByText("Tenant A Slack")).toBeNull();

    expect(listChannels).toHaveBeenCalledWith(
      expect.objectContaining({ headers: { "X-OpenGent-Tenant": "tenant-a" } }),
    );
    expect(listChannels).toHaveBeenCalledWith(
      expect.objectContaining({ headers: { "X-OpenGent-Tenant": "tenant-b" } }),
    );
    expect(listDeliveries).not.toHaveBeenCalled();

    const deliveriesSection = screen.getByTestId("alert-deliveries-section");
    await user.click(deliveriesSection.querySelector("button")!);
    await waitFor(() =>
      expect(listDeliveries).toHaveBeenCalledWith(
        expect.objectContaining({ headers: { "X-OpenGent-Tenant": "tenant-b" } }),
      ),
    );

    setCurrentTenant("tenant-stale");
    await user.click(screen.getByRole("button", { name: i18n.t("settings:alerts.test") }));
    await waitFor(() => {
      expect(testChannel).toHaveBeenCalledWith({
        path: { channel: "ac_b" },
        headers: { "X-OpenGent-Tenant": "tenant-b" },
      });
    });

    await user.click(screen.getByRole("button", { name: i18n.t("settings:alerts.create") }));
    await fillInput(user, await screen.findByLabelText(i18n.t("settings:alerts.name")), "New Hook");
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("settings:alerts.url")),
      "https://hooks.example.com/alert",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() => {
      expect(createChannel).toHaveBeenCalledWith(
        expect.objectContaining({ headers: { "X-OpenGent-Tenant": "tenant-b" } }),
      );
    });

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.delete") }));
    const confirmDeleteButtons = screen.getAllByRole("button", {
      name: i18n.t("common:actions.delete"),
    });
    await user.click(confirmDeleteButtons.at(-1)!);
    await waitFor(() => {
      expect(deleteChannel).toHaveBeenCalledWith({
        path: { channel: "ac_b" },
        headers: { "X-OpenGent-Tenant": "tenant-b" },
      });
    });
  });

  it("auto-clears blank credentials on webhook host change without blocking save and expands >10 deliveries", async () => {
    const channelWithCreds: AlertChannel = {
      ...CHANNELS[0]!,
      id: "ac_hook",
      name: "Signed Webhook",
      channel_type: "webhook",
      url_host: "hooks.example.com",
      has_secret: true,
      header_names: ["Authorization"],
    };
    const deliveries = Array.from({ length: 12 }, (_, idx) => ({
      id: `dlv_${idx + 1}`,
      channel_id: "ac_hook",
      event_type: `budget.threshold.${idx + 1}`,
      status: "delivered" as const,
      attempt_count: 1,
      status_code: 200,
      created_at: `2026-10-20T08:${String(idx).padStart(2, "0")}:00Z`,
    }));
    vi.spyOn(api.tenants, "listAlertChannels").mockResolvedValue({ items: [channelWithCreds] });
    const listDeliveries = vi
      .spyOn(api.tenants, "listAlertDeliveries")
      .mockResolvedValue({ items: deliveries });
    const updateSpy = vi
      .spyOn(api.tenants, "updateAlertChannel")
      .mockResolvedValue({ ...channelWithCreds, url_host: "other.example.net", has_secret: false });
    const user = userEvent.setup();

    renderWithQueryClient(<AlertChannelsCard tenant="acme" />);
    expect((await screen.findAllByText("Signed Webhook")).length).toBeGreaterThanOrEqual(1);
    expect(listDeliveries).not.toHaveBeenCalled();

    const deliveriesSection = screen.getByTestId("alert-deliveries-section");
    expect(screen.queryByText("budget.threshold.10")).toBeNull();
    await user.click(deliveriesSection.querySelector("button")!);
    expect(await screen.findByText("budget.threshold.10")).toBeVisible();
    expect(screen.queryByText("budget.threshold.12")).toBeNull();
    await user.click(
      screen.getByRole("button", {
        name: i18n.t("settings:alerts.showAllDeliveries", { count: 12 }),
      }),
    );
    expect(await screen.findByText("budget.threshold.12")).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.edit") }));
    expect(
      await screen.findByText(
        i18n.t("settings:alerts.urlKeepHintWithHost", { host: "hooks.example.com" }),
      ),
    ).toBeVisible();
    const urlInput = screen.getByLabelText(i18n.t("settings:alerts.url"));
    await fillInput(user, urlInput, "https://other.example.net/hook");
    expect(await screen.findByText(i18n.t("settings:alerts.secretOriginChangeHint"))).toBeVisible();
    expect(screen.getByText(i18n.t("settings:otlp.headersOriginChangeHint"))).toBeVisible();

    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { channel: "ac_hook" },
        body: expect.objectContaining({
          config: expect.objectContaining({
            url: "https://other.example.net/hook",
            clear_secret: true,
            headers: {},
          }),
        }),
      }),
    );
  });

  it("virtualizes large alert channel lists with spacer rows while preserving search filtering", async () => {
    const many: AlertChannel[] = Array.from({ length: 120 }, (_, idx) => ({
      ...CHANNELS[idx % 2]!,
      id: `ac_many_${idx}`,
      name: `Channel ${String(idx).padStart(3, "0")}`,
    }));
    vi.spyOn(api.tenants, "listAlertChannels").mockResolvedValue({ items: many });
    vi.spyOn(api.tenants, "listAlertDeliveries").mockResolvedValue({ items: [] });
    const user = userEvent.setup();

    const { container } = renderWithQueryClient(<AlertChannelsCard tenant="acme" />);
    expect(await screen.findByText("Channel 000")).toBeVisible();
    const initialRows = container.querySelectorAll("tbody tr");
    expect(initialRows.length).toBeLessThan(40);
    expect(container.querySelectorAll('tbody tr[data-slot="table-spacer"]').length).toBeGreaterThan(
      0,
    );

    const search = screen.getByRole("textbox", {
      name: i18n.t("settings:alerts.searchPlaceholder"),
    });
    await fillInput(user, search, "Channel 115");
    expect(await screen.findByText("Channel 115")).toBeVisible();
    expect(screen.queryByText("Channel 000")).toBeNull();
  });

  it("rebinds virtual scroll listener after error recovery on >50 alert channels", async () => {
    const many: AlertChannel[] = Array.from({ length: 120 }, (_, idx) => ({
      ...CHANNELS[idx % 2]!,
      id: `ac_err_${idx}`,
      name: `Channel ${String(idx).padStart(3, "0")}`,
    }));
    const listChannels = vi
      .spyOn(api.tenants, "listAlertChannels")
      .mockResolvedValueOnce({ items: many })
      .mockRejectedValueOnce(new Error("transient outage"))
      .mockResolvedValueOnce({ items: many });
    vi.spyOn(api.tenants, "listAlertDeliveries").mockResolvedValue({ items: [] });

    const user = userEvent.setup();
    const { container, queryClient } = renderWithQueryClient(<AlertChannelsCard tenant="acme" />);
    expect(await screen.findByText("Channel 000")).toBeVisible();

    await queryClient.refetchQueries({ queryKey: settingsKeys.alertChannels("acme") });
    const retryBtn = await screen.findByRole("button", { name: i18n.t("common:actions.retry") });
    await user.click(retryBtn);

    expect(await screen.findByText("Channel 000")).toBeVisible();
    expect(listChannels).toHaveBeenCalledTimes(3);

    const scroller = container.querySelector<HTMLDivElement>('[data-slot="table-container"]')!;
    scroller.scrollTop = 120 * 56;
    fireEvent.scroll(scroller);
    expect(await screen.findByText("Channel 119")).toBeVisible();
  });

  it("uses 2-state event subscription mode requiring >=1 custom event and lists invalid email addresses", async () => {
    vi.spyOn(api.tenants, "listAlertChannels").mockResolvedValue({ items: [] });
    vi.spyOn(api.tenants, "listAlertDeliveries").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.tenants, "createAlertChannel").mockResolvedValue(CHANNELS[1]!);
    const user = userEvent.setup();

    renderWithQueryClient(<AlertChannelsCard tenant="acme" />);
    await user.click(await screen.findByRole("button", { name: i18n.t("settings:alerts.create") }));
    await fillInput(user, screen.getByLabelText(i18n.t("settings:alerts.name")), "Finance Alert");
    await user.click(screen.getByRole("combobox", { name: i18n.t("settings:alerts.type") }));
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:alerts.types.email") }),
    );
    const recipients = screen.getByLabelText(i18n.t("settings:alerts.recipients"));
    await fillInput(user, recipients, "valid@example.com, bad-email, oops@");
    expect(
      screen.getByText(
        i18n.t("settings:alerts.recipientsInvalidList", { emails: "bad-email, oops@" }),
      ),
    ).toBeVisible();

    await user.clear(recipients);
    await fillInput(user, recipients, "valid@example.com");

    await user.click(
      screen.getByRole("button", { name: i18n.t("settings:alerts.eventModeCustom") }),
    );
    expect(screen.getByText(i18n.t("settings:alerts.eventsRequired"))).toBeVisible();
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeDisabled();

    await user.click(screen.getByText(i18n.t("settings:alerts.eventNames.budget_exceeded")));
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: expect.objectContaining({
            events: ["budget_exceeded"],
            config: { recipients: ["valid@example.com"] },
          }),
        }),
      ),
    );
  });
});
