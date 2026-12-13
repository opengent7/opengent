import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";
import { advanceSessionEpoch } from "~/features/auth/session";
import { usePreferenceSync } from "~/features/shell/usePreferenceSync";
import { useThemeStore } from "~/stores/theme";

const mockMe = vi.hoisted(() => ({
  current: {
    user: {
      id: "usr_a",
      email: "a@acme.test",
      name: "Admin A",
      is_super_admin: true,
      must_change_password: false,
      preferences: { theme: "light" as const, color_theme: "zinc" as const },
    },
    tenants: [],
  },
}));

vi.mock("~/features/shell/context", () => ({
  useMe: () => mockMe.current,
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function Probe() {
  usePreferenceSync();
  return null;
}

describe("usePreferenceSync cross-account isolation", () => {
  it("ignores a late preference save response after sign-out / session epoch change", async () => {
    let resolveUpdate!: (v: typeof mockMe.current) => void;
    vi.spyOn(api.me, "update").mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveUpdate = resolve;
        }) as ReturnType<typeof api.me.update>,
    );

    const qc = new QueryClient();
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <Probe />
      </QueryClientProvider>,
    );

    act(() => {
      useThemeStore.getState().setMode("dark");
    });

    // Simulate sign-out clearing cache + advancing epoch + unmounting AppShell.
    advanceSessionEpoch();
    qc.clear();
    unmount();

    // User A's late preference save resolves after User A signed out.
    await act(async () => {
      resolveUpdate(mockMe.current);
      await Promise.resolve();
    });

    expect(qc.getQueryData(meKeys.me())).toBeUndefined();
  });
});
