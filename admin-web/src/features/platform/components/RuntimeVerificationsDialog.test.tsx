import type { components } from "@opengent/sdk";
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  RuntimeVerificationsDialog,
  VERIFICATION_POLL_INTERVAL_MS,
} from "~/features/platform/components/RuntimeVerificationsDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Verification = components["schemas"]["RuntimeVerification"];

function makeVerification(status: Verification["status"]): Verification {
  return {
    id: "rvf_1",
    runtime_version_id: "rtv_1",
    tenant_id: "tnt_1",
    status,
    error: "",
    created_by: "usr_super",
    created_at: "2026-10-20T08:00:00Z",
    updated_at: "2026-10-20T08:00:00Z",
    finished_at: status === "passed" || status === "failed" ? "2026-10-20T08:01:00Z" : undefined,
    report: {
      checks: [
        {
          name: "runtime_running",
          status: status === "passed" ? "pass" : "skip",
          detail: "ok",
        },
      ],
    },
  };
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("RuntimeVerificationsDialog polling", () => {
  it("automatically polls while status is pending/running and stops once terminal", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const list = vi
      .spyOn(api.runtimes, "listVerifications")
      .mockResolvedValueOnce({ items: [makeVerification("running")] })
      .mockResolvedValueOnce({ items: [makeVerification("passed")] });

    renderWithQueryClient(<RuntimeVerificationsDialog version="0.5.0" onClose={vi.fn()} />);

    await waitFor(() => expect(list).toHaveBeenCalledTimes(1));
    expect(await screen.findByTestId("verification-auto-refresh")).toBeVisible();
    expect(screen.getByText(i18n.t("status:verification.running"))).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(VERIFICATION_POLL_INTERVAL_MS + 100);
    });

    await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.getByText(i18n.t("status:verification.passed"))).toBeVisible(),
    );
    expect(screen.queryByTestId("verification-auto-refresh")).toBeNull();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(VERIFICATION_POLL_INTERVAL_MS * 3);
    });
    expect(list).toHaveBeenCalledTimes(2);
  });

  it("polls only page 1 even when multi-page history exists, and stops polling while browsing older pages", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const list = vi.spyOn(api.runtimes, "listVerifications").mockImplementation(async (args) =>
      args.query?.page_token === "p2"
        ? {
            items: [{ ...makeVerification("passed"), id: "rvf_old" }],
          }
        : {
            items: [{ ...makeVerification("running"), id: "rvf_live" }],
            next_page_token: "p2",
          },
    );

    renderWithQueryClient(<RuntimeVerificationsDialog version="0.5.0" onClose={vi.fn()} />);

    await waitFor(() => expect(list).toHaveBeenCalledTimes(1));
    expect(list).toHaveBeenLastCalledWith(
      expect.objectContaining({
        path: { runtime_version: "0.5.0" },
        query: { page_size: 100 },
      }),
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(VERIFICATION_POLL_INTERVAL_MS + 100);
    });
    expect(list).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() => expect(list).toHaveBeenCalledTimes(3));
    expect(list).toHaveBeenLastCalledWith(
      expect.objectContaining({
        query: { page_size: 100, page_token: "p2" },
      }),
    );
    expect(screen.queryByTestId("verification-auto-refresh")).toBeNull();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(VERIFICATION_POLL_INTERVAL_MS * 3);
    });
    expect(list).toHaveBeenCalledTimes(3);
  });
});
