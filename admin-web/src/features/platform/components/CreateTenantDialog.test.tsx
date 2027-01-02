import { cleanup, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { CreateTenantDialog } from "~/features/platform/components/CreateTenantDialog";
import { i18n } from "~/i18n";
import { getTimeZones } from "~/lib/timezones";
import { fillInput, renderWithQueryClient } from "~/test/render";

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

describe("CreateTenantDialog", () => {
  it("caps synchronous Intl.DateTimeFormat calls on cold open and search, and formats batch 2 on Show more", async () => {
    vi.spyOn(api.plans, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.platform, "getSystemSettings").mockResolvedValue({
      default_locale: "zh-CN",
      default_timezone: "Asia/Shanghai",
    } as never);

    const user = userEvent.setup();
    const origRic = window.requestIdleCallback;
    const origCic = window.cancelIdleCallback;
    window.requestIdleCallback = (() => 1) as typeof window.requestIdleCallback;
    window.cancelIdleCallback = (() => {}) as typeof window.cancelIdleCallback;
    try {
      const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
      renderWithQueryClient(<CreateTenantDialog onClose={vi.fn()} />);

      const tzTrigger = await screen.findByRole("combobox", { name: /Asia\/Shanghai/ });
      dtfSpy.mockClear();
      await user.click(tzTrigger);
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(34);

      const zones = getTimeZones();
      const batch2Zone = zones[75]!;
      const showMore = await screen.findByRole("button", {
        name: i18n.t("common:actions.showMore"),
      });
      await user.click(showMore);

      const batch2Option = await screen.findByRole("option", {
        name: new RegExp(batch2Zone.replace("/", "\\/")),
      });
      expect(batch2Option.textContent).toContain(batch2Zone);
      expect(batch2Option.textContent).toMatch(/GMT/);
      expect(batch2Option.textContent).not.toBe(batch2Zone);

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
