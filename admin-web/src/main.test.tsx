import { afterEach, describe, expect, it, vi } from "vite-plus/test";

afterEach(() => {
  vi.resetModules();
  vi.restoreAllMocks();
  document.body.innerHTML = "";
});

describe("main boot waterfall", () => {
  it("mounts React immediately after common i18n loads while prefetching route namespaces in parallel", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/platform/settings");

    let resolveEnsure!: () => void;
    const ensurePromise = new Promise<void>((resolve) => {
      resolveEnsure = resolve;
    });

    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(() => Promise.resolve());
    const ensureNamespaces = vi.fn(() => ensurePromise);
    const routeNamespacesForPath = vi.fn(() => ["common", "nav", "platform", "settings"]);
    const shouldPrimeBootSession = vi.fn(() => false);
    const primeBootSession = vi.fn();

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession,
      primeBootSession,
    }));
    vi.doMock("~/i18n", () => ({
      initI18n,
      ensureNamespaces,
      routeNamespacesForPath,
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(initI18n).toHaveBeenCalledWith(undefined, ["common"]);
    expect(routeNamespacesForPath).toHaveBeenCalledWith("/admin/platform/settings");
    expect(ensureNamespaces).toHaveBeenCalledWith(["common", "nav", "platform", "settings"]);
    expect(createRoot).toHaveBeenCalledWith(rootEl);
    expect(render).toHaveBeenCalledTimes(1);

    resolveEnsure();
    await ensurePromise;
  });

  it("swallows background ensureNamespaces rejections without unhandled errors", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(() => Promise.resolve());
    const ensureNamespaces = vi.fn(() => Promise.reject(new Error("network offline")));
    const routeNamespacesForPath = vi.fn(() => ["common", "platform"]);

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => false,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n,
      ensureNamespaces,
      routeNamespacesForPath,
    }));

    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    try {
      await import("./main");
      await new Promise((r) => setTimeout(r, 10));
      expect(render).toHaveBeenCalledTimes(1);
      expect(unhandled).not.toHaveBeenCalled();
    } finally {
      process.off("unhandledRejection", unhandled);
    }
  });

  it("suppresses unhandled rejections in __root beforeLoad while propagating namespace load errors in loader", async () => {
    const loadError = new Error("namespace chunk load failed");
    const ensureNamespaces = vi.fn(() => Promise.reject(loadError));
    const routeNamespacesForPath = vi.fn(() => ["common", "platform", "settings"]);

    vi.doMock("~/i18n", () => ({
      ensureNamespaces,
      routeNamespacesForPath,
    }));

    const { Route } = await import("~/routes/__root");
    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    try {
      const ctx = { location: { pathname: "/admin/platform/settings" } } as never;
      expect(typeof Route.options.beforeLoad).toBe("function");
      expect(typeof Route.options.loader).toBe("function");
      if (typeof Route.options.beforeLoad === "function") {
        Route.options.beforeLoad(ctx);
      }
      if (typeof Route.options.loader === "function") {
        await expect(Route.options.loader(ctx)).rejects.toThrow("namespace chunk load failed");
      }
      await new Promise((r) => setTimeout(r, 10));
      expect(ensureNamespaces).toHaveBeenCalledTimes(2);
      expect(unhandled).not.toHaveBeenCalled();
    } finally {
      process.off("unhandledRejection", unhandled);
    }
  });
});
