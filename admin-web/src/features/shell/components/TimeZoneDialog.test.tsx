import { cleanup, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { TimeZoneDialog } from "~/features/shell/components/TimeZoneDialog";
import { i18n } from "~/i18n";
import { getTimeZones } from "~/lib/timezones";
import { fillInput, renderWithQueryClient } from "~/test/render";

vi.mock("~/features/shell/context", () => ({
  useMe: () => ({
    user: { id: "usr_1", email: "a@example.com", name: "Alice", timezone: undefined },
    tenants: [],
  }),
  useCurrentTenant: () => undefined,
}));

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("TimeZoneDialog", () => {
  it("formats batch-2 timezones with localized names and UTC offsets when clicking Show more on cold open", async () => {
    const user = userEvent.setup();
    const zones = getTimeZones();
    const batch2Zone = zones[75]!;

    renderWithQueryClient(<TimeZoneDialog open onOpenChange={vi.fn()} />);

    const tzTrigger = await screen.findByRole("combobox");
    await user.click(tzTrigger);

    const showMore = await screen.findByRole("button", { name: i18n.t("common:actions.showMore") });
    await user.click(showMore);

    const batch2Option = await screen.findByRole("option", {
      name: new RegExp(batch2Zone.replace("/", "\\/")),
    });
    await waitFor(() => {
      expect(batch2Option.textContent).toContain(batch2Zone);
      expect(batch2Option.textContent).toMatch(/GMT/);
      expect(batch2Option.textContent).not.toBe(batch2Zone);
    });
  });

  it("caps synchronous Intl.DateTimeFormat calls on cold open, Show more click, and single-character search", async () => {
    const user = userEvent.setup();
    const origRic = window.requestIdleCallback;
    const origCic = window.cancelIdleCallback;
    window.requestIdleCallback = (() => 1) as typeof window.requestIdleCallback;
    window.cancelIdleCallback = (() => {}) as typeof window.cancelIdleCallback;
    try {
      const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
      renderWithQueryClient(<TimeZoneDialog open onOpenChange={vi.fn()} />);

      const tzTrigger = await screen.findByRole("combobox");
      dtfSpy.mockClear();
      await user.click(tzTrigger);
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(34);

      const showMore = await screen.findByRole("button", {
        name: i18n.t("common:actions.showMore"),
      });
      dtfSpy.mockClear();
      await user.click(showMore);
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(34);

      const searchInput = await screen.findByPlaceholderText(
        i18n.t("common:search.placeholderTimeZone"),
      );
      dtfSpy.mockClear();
      await fillInput(user, searchInput, "a");
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(34);
    } finally {
      window.requestIdleCallback = origRic;
      window.cancelIdleCallback = origCic;
    }
  });
});
