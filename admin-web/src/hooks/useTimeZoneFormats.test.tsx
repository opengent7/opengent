import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { setCurrentTimeZone } from "~/lib/timezones";

function DateProbe() {
  const { formatDateTime, timeZone } = useTimeZoneFormats();
  return (
    <output data-testid="date" data-time-zone={timeZone}>
      {formatDateTime("2026-01-01T02:00:00Z", "en-US")}
    </output>
  );
}

afterEach(() => setCurrentTimeZone());

describe("useTimeZoneFormats", () => {
  it("updates an already mounted date when the account preference changes", () => {
    setCurrentTimeZone(undefined, "Asia/Shanghai");
    render(<DateProbe />);
    expect(screen.getByTestId("date")).toHaveAttribute("data-time-zone", "Asia/Shanghai");
    expect(screen.getByTestId("date")).toHaveTextContent("Jan 1, 2026");

    act(() => setCurrentTimeZone("America/New_York", "Asia/Shanghai"));

    expect(screen.getByTestId("date")).toHaveAttribute("data-time-zone", "America/New_York");
    expect(screen.getByTestId("date")).toHaveTextContent("Dec 31, 2025");
  });

  it("keeps a valid user preference across tenant switches and follows tenants when cleared", () => {
    setCurrentTimeZone("America/New_York", "Asia/Shanghai");
    render(<DateProbe />);

    act(() => setCurrentTimeZone("America/New_York", "Europe/London"));
    expect(screen.getByTestId("date")).toHaveAttribute("data-time-zone", "America/New_York");
    expect(screen.getByTestId("date")).toHaveTextContent("Dec 31, 2025");

    act(() => setCurrentTimeZone(undefined, "Europe/London"));
    expect(screen.getByTestId("date")).toHaveAttribute("data-time-zone", "Europe/London");
    expect(screen.getByTestId("date")).toHaveTextContent("Jan 1, 2026");
  });

  it("reuses cached Intl.DateTimeFormat instances across re-renders in the same time zone", () => {
    setCurrentTimeZone("Asia/Tokyo");
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    try {
      const { rerender } = render(<DateProbe />);
      const countAfterMount = dtfSpy.mock.calls.length;
      rerender(<DateProbe />);
      expect(dtfSpy.mock.calls.length).toBe(countAfterMount);
    } finally {
      dtfSpy.mockRestore();
    }
  });
});
