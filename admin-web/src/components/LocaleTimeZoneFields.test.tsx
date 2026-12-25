import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { LocaleTimeZoneFields } from "~/components/LocaleTimeZoneFields";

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
});
