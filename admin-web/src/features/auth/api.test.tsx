import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import { signupOptionsQuery } from "~/features/auth/api";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("signupOptionsQuery", () => {
  it("configures 5m staleTime and avoids redundant refetches across 5 remounts within the stale window", async () => {
    vi.useFakeTimers();
    expect(signupOptionsQuery().staleTime).toBe(5 * 60_000);

    const getOptions = vi
      .spyOn(api.auth, "getSignupOptions")
      .mockResolvedValue({ mode: "approval" });
    const qc = createQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    for (let mount = 0; mount < 5; mount += 1) {
      if (mount > 0) {
        await act(async () => {
          await vi.advanceTimersByTimeAsync(16_000);
        });
      }
      const { result, unmount } = renderHook(() => useQuery(signupOptionsQuery()), { wrapper });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10);
      });
      expect(result.current.data?.mode).toBe("approval");
      unmount();
    }

    expect(getOptions).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(180_000);
    });
    const stillFresh = renderHook(() => useQuery(signupOptionsQuery()), { wrapper });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(stillFresh.result.current.data?.mode).toBe("approval");
    stillFresh.unmount();
    expect(getOptions).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(70_000);
    });
    const afterStaleWindow = renderHook(() => useQuery(signupOptionsQuery()), { wrapper });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(afterStaleWindow.result.current.data?.mode).toBe("approval");
    afterStaleWindow.unmount();
    expect(getOptions).toHaveBeenCalledTimes(2);

    qc.clear();
  });
});
