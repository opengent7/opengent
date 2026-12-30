import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, fireEvent, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { platformKeys } from "~/features/platform/api";
import { SectionTabs } from "~/features/shell/components/SectionTabs";

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null, platform: false }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    branding: {},
    security_policy: { instance_model_gateway: true },
  }),
  useIsPlatformArea: () => accessRef.platform,
}));

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
  accessRef.platform = false;
});

describe("SectionTabs scroll fade rAF coalescing", () => {
  it("coalesces burst scroll events into a single rAF, avoids redundant dataset.fade writes, and cancels pending rAF on unmount", async () => {
    accessRef.current = {
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    };
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      branding: {},
      security_policy: { instance_model_gateway: true },
    } as never);

    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;

    const rafSpy = vi.fn((cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    const cancelRafSpy = vi.fn((id: number) => {
      callbacks.delete(id);
    });
    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    class FakeResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    }

    vi.stubGlobal("requestAnimationFrame", rafSpy);
    vi.stubGlobal("cancelAnimationFrame", cancelRafSpy);
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);

    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const root = createRootRoute();
      const usageRoute = createRoute({
        getParentRoute: () => root,
        path: "/t/$tenantSlug/usage",
        component: () => <SectionTabs />,
      });
      const router = createRouter({
        routeTree: root.addChildren([usageRoute]),
        history: createMemoryHistory({ initialEntries: ["/t/acme/usage"] }),
      });

      const { container, unmount } = render(
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      let nav: HTMLElement | null = null;
      await vi.waitFor(() => {
        nav = container.querySelector<HTMLElement>("nav");
        expect(nav).not.toBeNull();
      });
      const el = nav!;
      expect(el.dataset.fade).toBe("none");

      let scrollLeftVal = 0;
      Object.defineProperty(el, "clientWidth", { configurable: true, value: 200 });
      Object.defineProperty(el, "scrollWidth", { configurable: true, value: 500 });
      Object.defineProperty(el, "scrollLeft", {
        configurable: true,
        get: () => scrollLeftVal,
        set: (v: number) => {
          scrollLeftVal = v;
        },
      });

      const mutations: MutationRecord[] = [];
      const mo = new MutationObserver((records) => mutations.push(...records));
      mo.observe(el, { attributes: true, attributeFilter: ["data-fade"] });
      rafSpy.mockClear();

      scrollLeftVal = 40;
      for (let i = 0; i < 8; i++) {
        fireEvent.scroll(el);
      }
      expect(rafSpy).toHaveBeenCalledTimes(1);

      act(() => {
        flushAll();
      });
      mutations.push(...mo.takeRecords());
      expect(el.dataset.fade).toBe("both");
      expect(mutations).toHaveLength(1);

      scrollLeftVal = 80;
      fireEvent.scroll(el);
      act(() => {
        flushAll();
      });
      mutations.push(...mo.takeRecords());
      expect(el.dataset.fade).toBe("both");
      expect(mutations).toHaveLength(1);

      scrollLeftVal = 120;
      fireEvent.scroll(el);
      const pendingId = rafSpy.mock.results.at(-1)?.value as number;
      mo.disconnect();
      unmount();
      expect(cancelRafSpy).toHaveBeenCalledWith(pendingId);
      expect(callbacks.size).toBe(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("still computes fade and handles scroll when ResizeObserver is unavailable", async () => {
    accessRef.current = {
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    };
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      branding: {},
      security_policy: { instance_model_gateway: true },
    } as never);

    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;

    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      callbacks.delete(id);
    });
    vi.stubGlobal("ResizeObserver", undefined);

    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const root = createRootRoute();
      const usageRoute = createRoute({
        getParentRoute: () => root,
        path: "/t/$tenantSlug/usage",
        component: () => <SectionTabs />,
      });
      const router = createRouter({
        routeTree: root.addChildren([usageRoute]),
        history: createMemoryHistory({ initialEntries: ["/t/acme/usage"] }),
      });

      const { container } = render(
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      let nav: HTMLElement | null = null;
      await vi.waitFor(() => {
        nav = container.querySelector<HTMLElement>("nav");
        expect(nav).not.toBeNull();
      });
      const el = nav!;
      expect(el.dataset.fade).toBe("none");

      let scrollLeftVal = 0;
      Object.defineProperty(el, "clientWidth", { configurable: true, value: 200 });
      Object.defineProperty(el, "scrollWidth", { configurable: true, value: 500 });
      Object.defineProperty(el, "scrollLeft", {
        configurable: true,
        get: () => scrollLeftVal,
        set: (v: number) => {
          scrollLeftVal = v;
        },
      });

      scrollLeftVal = 50;
      fireEvent.scroll(el);
      act(() => {
        flushAll();
      });
      expect(el.dataset.fade).toBe("both");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("attaches zero enabled image-build-settings observers when rendered outside the customImages tab section", async () => {
    accessRef.current = {
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: true,
      tenantRole: null,
      viaPlatform: true,
      managedProjectIds: [],
    };
    const getImageSettings = vi.spyOn(api.platform, "getImageBuildSettings");
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      branding: {},
      security_policy: { instance_model_gateway: true },
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute();
    const usageRoute = createRoute({
      getParentRoute: () => root,
      path: "/t/$tenantSlug/usage",
      component: () => <SectionTabs />,
    });
    const router = createRouter({
      routeTree: root.addChildren([usageRoute]),
      history: createMemoryHistory({ initialEntries: ["/t/acme/usage"] }),
    });

    const { container } = render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    await vi.waitFor(() => {
      expect(container.querySelector("nav")).not.toBeNull();
    });
    expect(getImageSettings).not.toHaveBeenCalled();
    const imgQuery = client.getQueryCache().find({ queryKey: platformKeys.imageBuild() });
    const enabledObservers =
      imgQuery?.observers.filter((obs) => obs.options.enabled !== false) ?? [];
    expect(enabledObservers).toHaveLength(0);
  });
});
