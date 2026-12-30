import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { platformKeys } from "~/features/platform/api";
import {
  PENDING_DEFER_FALLBACK_MS,
  setPendingDeferEnabledForTest,
  usePlatformPendingCounts,
  useTenantPendingCounts,
} from "~/features/shell/pending";

const mocks = vi.hoisted(() => ({ access: vi.fn<() => TenantAccess | null>() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN_ACME: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const ADMIN_GLOBEX: TenantAccess = {
  ...ADMIN_ACME,
  tenant: { id: "tnt_globex", slug: "globex", name: "Globex", status: "active" },
};

const VIA_PLATFORM: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: true,
  tenantRole: null,
  viaPlatform: true,
  managedProjectIds: [],
};

afterEach(() => {
  setPendingDeferEnabledForTest(undefined);
  vi.useRealTimers();
  vi.restoreAllMocks();
  mocks.access.mockReset();
});

describe("pending counts Wave-6 deferral and zero-observer gating", () => {
  it("attaches zero enabled image-build-settings observers when called with null access even under viaPlatform context", () => {
    mocks.access.mockReturnValue(VIA_PLATFORM);
    const getImageSettings = vi.spyOn(api.platform, "getImageBuildSettings");
    const egress = vi.spyOn(api.egress, "listRuleRequests");
    const providers = vi.spyOn(api.providers, "listRequests");
    const images = vi.spyOn(api.customImages, "list");
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );

    const { result } = renderHook(() => useTenantPendingCounts(null), { wrapper });
    expect(result.current.hasScope).toBe(false);
    expect(result.current.total).toBe(0);
    expect(getImageSettings).not.toHaveBeenCalled();
    expect(egress).not.toHaveBeenCalled();
    expect(providers).not.toHaveBeenCalled();
    expect(images).not.toHaveBeenCalled();
    const imgQuery = client.getQueryCache().find({ queryKey: platformKeys.imageBuild() });
    const enabledObservers =
      imgQuery?.observers.filter((obs) => obs.options.enabled !== false) ?? [];
    expect(enabledObservers).toHaveLength(0);
  });

  it("defers tenant pending badge queries by 150ms fallback when requestIdleCallback is absent, then resolves counts", async () => {
    setPendingDeferEnabledForTest(true);
    mocks.access.mockReturnValue(ADMIN_ACME);
    const egress = vi
      .spyOn(api.egress, "listRuleRequests")
      .mockResolvedValue({ items: [], total: 2 } as never);
    const providers = vi
      .spyOn(api.providers, "listRequests")
      .mockResolvedValue({ items: [], total: 1 } as never);
    const images = vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [{ id: "cim_1", name: "img", pending_revisions: 3 }],
    } as never);

    vi.useFakeTimers();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );

    const { result } = renderHook(() => useTenantPendingCounts(ADMIN_ACME), { wrapper });

    expect(result.current.hasScope).toBe(true);
    expect(result.current.isPending).toBe(true);
    expect(egress).not.toHaveBeenCalled();
    expect(providers).not.toHaveBeenCalled();
    expect(images).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(PENDING_DEFER_FALLBACK_MS - 1);
    });
    expect(egress).not.toHaveBeenCalled();
    expect(providers).not.toHaveBeenCalled();
    expect(images).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(egress).toHaveBeenCalledTimes(1);
    expect(providers).toHaveBeenCalledTimes(1);
    expect(images).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(result.current.total).toBe(4);
    vi.useRealTimers();
  });

  it("defers via requestIdleCallback when available, cancels cleanly on unmount, and re-defers on tenant switch", async () => {
    setPendingDeferEnabledForTest(true);
    mocks.access.mockReturnValue(ADMIN_ACME);
    const egress = vi
      .spyOn(api.egress, "listRuleRequests")
      .mockResolvedValue({ items: [], total: 1 } as never);
    const providers = vi
      .spyOn(api.providers, "listRequests")
      .mockResolvedValue({ items: [], total: 0 } as never);
    const images = vi.spyOn(api.customImages, "list").mockResolvedValue({ items: [] } as never);

    const idleQueue = new Map<number, IdleRequestCallback>();
    let nextId = 1;
    const origRic = globalThis.requestIdleCallback;
    const origCancelRic = globalThis.cancelIdleCallback;
    vi.stubGlobal(
      "requestIdleCallback",
      vi.fn((cb: IdleRequestCallback) => {
        const id = nextId++;
        idleQueue.set(id, cb);
        return id;
      }),
    );
    const cancelSpy = vi.fn((id: number) => {
      idleQueue.delete(id);
    });
    vi.stubGlobal("cancelIdleCallback", cancelSpy);

    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const wrapper = ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      );

      const first = renderHook(() => useTenantPendingCounts(ADMIN_ACME), { wrapper });
      expect(idleQueue.size).toBe(1);
      expect(egress).not.toHaveBeenCalled();
      first.unmount();
      expect(cancelSpy).toHaveBeenCalledTimes(1);
      expect(idleQueue.size).toBe(0);
      expect(egress).not.toHaveBeenCalled();

      const second = renderHook(({ acc }: { acc: TenantAccess }) => useTenantPendingCounts(acc), {
        wrapper,
        initialProps: { acc: ADMIN_ACME },
      });
      expect(egress).not.toHaveBeenCalled();
      act(() => {
        for (const [id, cb] of Array.from(idleQueue.entries())) {
          idleQueue.delete(id);
          cb({ didTimeout: false, timeRemaining: () => 50 });
        }
      });
      await waitFor(() => expect(egress).toHaveBeenCalledTimes(1));
      expect(providers).toHaveBeenCalledTimes(1);
      expect(images).toHaveBeenCalledTimes(1);

      egress.mockClear();
      mocks.access.mockReturnValue(ADMIN_GLOBEX);
      second.rerender({ acc: ADMIN_GLOBEX });
      expect(egress).not.toHaveBeenCalled();
      expect(idleQueue.size).toBe(1);

      act(() => {
        for (const [id, cb] of Array.from(idleQueue.entries())) {
          idleQueue.delete(id);
          cb({ didTimeout: false, timeRemaining: () => 50 });
        }
      });
      await waitFor(() => expect(egress).toHaveBeenCalledTimes(1));
    } finally {
      vi.stubGlobal("requestIdleCallback", origRic);
      vi.stubGlobal("cancelIdleCallback", origCancelRic);
    }
  });

  it("defers platform pending signup counts and limits scoped tenant pending counts to customImages", async () => {
    setPendingDeferEnabledForTest(true);
    mocks.access.mockReturnValue(ADMIN_ACME);
    const signups = vi
      .spyOn(api.platform, "listSignupRequests")
      .mockResolvedValue({ items: [{ id: "s1" }] } as never);
    const egress = vi.spyOn(api.egress, "listRuleRequests");
    const providers = vi.spyOn(api.providers, "listRequests");
    const images = vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [{ id: "cim_1", pending_revisions: 2 }],
    } as never);

    vi.useFakeTimers();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );

    const { result } = renderHook(
      () => ({
        platform: usePlatformPendingCounts(true),
        scoped: useTenantPendingCounts(ADMIN_ACME, { scopes: ["customImages"] }),
      }),
      { wrapper },
    );

    expect(signups).not.toHaveBeenCalled();
    expect(images).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(PENDING_DEFER_FALLBACK_MS);
    });
    expect(signups).toHaveBeenCalledTimes(1);
    expect(images).toHaveBeenCalledTimes(1);
    expect(egress).not.toHaveBeenCalled();
    expect(providers).not.toHaveBeenCalled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(result.current.platform.signupRequests).toBe(1);
    expect(result.current.scoped.customImages).toBe(1);
    vi.useRealTimers();
  });
});
