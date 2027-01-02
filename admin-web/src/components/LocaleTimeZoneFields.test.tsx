import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { LocaleTimeZoneFields } from "~/components/LocaleTimeZoneFields";
import { i18n } from "~/i18n";
import { getTimeZones } from "~/lib/timezones";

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

describe("LocaleTimeZoneFields", () => {
  it("includes an IANA alias from timeZone in the picker options even without extraTimeZone", async () => {
    const user = userEvent.setup();
    const onTimeZoneChange = vi.fn();
    render(
      <LocaleTimeZoneFields
        locale="en-US"
        onLocaleChange={vi.fn()}
        timeZone="US/Eastern"
        onTimeZoneChange={onTimeZoneChange}
      />,
    );

    const tzTrigger = screen.getByRole("combobox", { name: /US\/Eastern/ });
    await user.click(tzTrigger);

    const aliasOption = await screen.findByRole("option", { name: /US\/Eastern/ });
    expect(aliasOption).toBeVisible();
    await user.click(aliasOption);
    expect(onTimeZoneChange).toHaveBeenCalledWith("US/Eastern");
  });

  it("formats batch-2 timezones with localized names and UTC offsets when clicking Show more on cold open", async () => {
    const user = userEvent.setup();
    const zones = getTimeZones();
    const batch2Zone = zones[75]!;

    render(
      <LocaleTimeZoneFields
        locale="en-US"
        onLocaleChange={vi.fn()}
        timeZone="UTC"
        onTimeZoneChange={vi.fn()}
      />,
    );

    const tzTrigger = screen.getByRole("combobox", { name: /UTC/ });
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
      render(
        <LocaleTimeZoneFields
          locale="en-US"
          onLocaleChange={vi.fn()}
          timeZone="UTC"
          onTimeZoneChange={vi.fn()}
        />,
      );

      dtfSpy.mockClear();
      const tzTrigger = screen.getByRole("combobox", { name: /UTC/ });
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
