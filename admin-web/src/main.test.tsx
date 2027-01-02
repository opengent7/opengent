import { afterEach, describe, expect, it, vi } from "vite-plus/test";

afterEach(() => {
  vi.resetModules();
  vi.restoreAllMocks();
  document.body.innerHTML = "";
});

describe("main boot waterfall", () => {
  it("loads common and active route namespaces together in initI18n and warms AppRoute when priming an app session", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/platform/settings");

    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(() => Promise.resolve());
    const routeNamespacesForPath = vi.fn(() => ["common", "nav", "platform", "settings"]);
    const shouldPrimeBootSession = vi.fn(() => true);
    const primeBootSession = vi.fn();
    const appPreload = vi.fn(() => Promise.resolve());
    const tenantPreload = vi.fn(() => Promise.resolve());
    const tenantIndexPreload = vi.fn(() => Promise.resolve());
    const loginPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/routes/_app", () => ({
      Route: { options: { component: { preload: appPreload } } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug", () => ({
      Route: { options: { component: { preload: tenantPreload } } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug/index", () => ({
      Route: { options: { component: { preload: tenantIndexPreload } } },
    }));
    vi.doMock("~/routes/login", () => ({
      Route: { options: { component: { preload: loginPreload } } },
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession,
      primeBootSession,
    }));
    vi.doMock("~/i18n", () => ({
      initI18n,
      routeNamespacesForPath,
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(primeBootSession).toHaveBeenCalledTimes(1);
    expect(routeNamespacesForPath).toHaveBeenCalledWith("/admin/platform/settings");
    expect(initI18n).toHaveBeenCalledWith(undefined, ["common", "nav", "platform", "settings"]);
    expect(appPreload).toHaveBeenCalledTimes(1);
    expect(tenantPreload).not.toHaveBeenCalled();
    expect(tenantIndexPreload).not.toHaveBeenCalled();
    expect(loginPreload).not.toHaveBeenCalled();
    expect(createRoot).toHaveBeenCalledWith(rootEl);
    expect(render).toHaveBeenCalledTimes(1);
  });

  it("does not preload AppRoute on /admin/login and warms LoginRoute instead", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/login");

    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(() => Promise.resolve());
    const routeNamespacesForPath = vi.fn(() => ["common", "auth"]);
    const appPreload = vi.fn(() => Promise.resolve());
    const loginPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/routes/_app", () => ({
      Route: { options: { component: { preload: appPreload } } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug/index", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/routes/login", () => ({
      Route: { options: { component: { preload: loginPreload } } },
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => true,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n,
      routeNamespacesForPath,
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(initI18n).toHaveBeenCalledWith(undefined, ["common", "auth"]);
    expect(appPreload).not.toHaveBeenCalled();
    expect(loginPreload).toHaveBeenCalledTimes(1);
    expect(render).toHaveBeenCalledTimes(1);
  });

  it("warms tenant layout and dashboard routes on /admin/t/:slug and swallows preload rejections", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/t/acme");

    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(() => Promise.resolve());
    const routeNamespacesForPath = vi.fn(() => ["common", "nav", "shell", "status", "dashboard"]);
    const appPreload = vi.fn(() => Promise.reject(new Error("chunk load failed")));
    const tenantPreload = vi.fn(() => Promise.resolve());
    const tenantIndexPreload = vi.fn(() => Promise.resolve());
    const tenantIndexPendingPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/routes/_app", () => ({
      Route: { options: { component: { preload: appPreload } } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug", () => ({
      Route: { options: { component: { preload: tenantPreload } } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug/index", () => ({
      Route: {
        options: {
          component: { preload: tenantIndexPreload },
          pendingComponent: { preload: tenantIndexPendingPreload },
        },
      },
    }));
    vi.doMock("~/routes/login", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => true,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n,
      routeNamespacesForPath,
    }));

    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    try {
      await import("./main");
      await new Promise((r) => setTimeout(r, 10));
      expect(appPreload).toHaveBeenCalledTimes(1);
      expect(tenantPreload).toHaveBeenCalledTimes(1);
      expect(tenantIndexPreload).toHaveBeenCalledTimes(1);
      expect(tenantIndexPendingPreload).toHaveBeenCalledTimes(1);
      expect(render).toHaveBeenCalledTimes(1);
      expect(unhandled).not.toHaveBeenCalled();
    } finally {
      process.off("unhandledRejection", unhandled);
    }
  });

  it("still mounts React when initI18n rejects during boot with zero unhandled rejections", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/login");

    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(() => Promise.reject(new Error("i18n chunk failed")));
    const routeNamespacesForPath = vi.fn(() => ["common", "auth"]);

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/routes/_app", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/routes/_app/t/$tenantSlug/index", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/routes/login", () => ({
      Route: { options: { component: {} } },
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => false,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n,
      routeNamespacesForPath,
    }));

    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    try {
      await import("./main");
      await new Promise((r) => setTimeout(r, 10));
      expect(createRoot).toHaveBeenCalledWith(rootEl);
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
