import { afterEach, describe, expect, it, vi } from "vite-plus/test";

afterEach(() => {
  Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
  vi.resetModules();
  vi.restoreAllMocks();
  document.body.innerHTML = "";
});

function createMockRouteTree(spies: {
  appPreload?: ReturnType<typeof vi.fn>;
  platformSettingsPreload?: ReturnType<typeof vi.fn>;
  tenantPreload?: ReturnType<typeof vi.fn>;
  tenantIndexPreload?: ReturnType<typeof vi.fn>;
  tenantIndexPendingPreload?: ReturnType<typeof vi.fn>;
  usageLoader?: ReturnType<typeof vi.fn>;
  usagePreload?: ReturnType<typeof vi.fn>;
  imagesNewPreload?: ReturnType<typeof vi.fn>;
  imageDetailPreload?: ReturnType<typeof vi.fn>;
  loginPreload?: ReturnType<typeof vi.fn>;
}) {
  return {
    id: "__root__",
    options: {},
    children: {
      LoginRoute: {
        id: "/login",
        options: {
          path: "/login",
          component: spies.loginPreload ? { preload: spies.loginPreload } : {},
        },
      },
      AppRoute: {
        id: "/_app",
        options: {
          id: "/_app",
          component: spies.appPreload ? { preload: spies.appPreload } : {},
        },
        children: {
          AppIndexRoute: {
            id: "/_app/",
            options: { path: "/" },
          },
          AppPlatformRoute: {
            id: "/_app/platform",
            options: { path: "/platform" },
            children: {
              AppPlatformSettingsRoute: {
                id: "/_app/platform/settings",
                options: {
                  path: "/settings",
                  component: spies.platformSettingsPreload
                    ? { preload: spies.platformSettingsPreload }
                    : {},
                },
              },
            },
          },
          AppTTenantSlugRoute: {
            id: "/_app/t/$tenantSlug",
            options: {
              path: "/t/$tenantSlug",
              component: spies.tenantPreload ? { preload: spies.tenantPreload } : {},
            },
            children: {
              AppTTenantSlugIndexRoute: {
                id: "/_app/t/$tenantSlug/",
                options: {
                  path: "/",
                  component: spies.tenantIndexPreload ? { preload: spies.tenantIndexPreload } : {},
                  ...(spies.tenantIndexPendingPreload
                    ? { pendingComponent: { preload: spies.tenantIndexPendingPreload } }
                    : {}),
                },
              },
              AppTTenantSlugUsageRoute: {
                id: "/_app/t/$tenantSlug/usage",
                options: {
                  path: "/usage",
                  ...(spies.usageLoader ? { preloadStaleTime: 0, loader: spies.usageLoader } : {}),
                  component: spies.usagePreload ? { preload: spies.usagePreload } : {},
                },
              },
              AppTTenantSlugConfigCustomImagesRoute: {
                id: "/_app/t/$tenantSlug/config/custom-images",
                options: { path: "/config/custom-images" },
                children: {
                  NewRoute: {
                    id: "/_app/t/$tenantSlug/config/custom-images/new",
                    options: {
                      path: "/new",
                      component: spies.imagesNewPreload ? { preload: spies.imagesNewPreload } : {},
                    },
                  },
                  DetailRoute: {
                    id: "/_app/t/$tenantSlug/config/custom-images/$imageId",
                    options: {
                      path: "/$imageId",
                      component: spies.imageDetailPreload
                        ? { preload: spies.imageDetailPreload }
                        : {},
                    },
                  },
                },
              },
            },
          },
        },
      },
    },
  };
}

describe("main boot waterfall", () => {
  it("preloads matched app and leaf chunks in parallel with i18nReady and passes pathname to primeBootSession", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/platform/settings");

    let resolveI18n!: () => void;
    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const initI18n = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveI18n = resolve;
        }),
    );
    const routeNamespacesForPath = vi.fn(() => ["common", "nav", "platform", "settings"]);
    const shouldPrimeBootSession = vi.fn(() => true);
    const primeBootSession = vi.fn();
    const appPreload = vi.fn(() => Promise.resolve());
    const platformSettingsPreload = vi.fn(() => Promise.resolve());
    const tenantPreload = vi.fn(() => Promise.resolve());
    const tenantIndexPreload = vi.fn(() => Promise.resolve());
    const loginPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({
        appPreload,
        platformSettingsPreload,
        tenantPreload,
        tenantIndexPreload,
        loginPreload,
      }),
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

    expect(primeBootSession).toHaveBeenCalledWith({ pathname: "/admin/platform/settings" });
    expect(routeNamespacesForPath).toHaveBeenCalledWith("/admin/platform/settings");
    expect(initI18n).toHaveBeenCalledWith(undefined, ["common", "nav", "platform", "settings"]);
    expect(appPreload).toHaveBeenCalledTimes(1);
    expect(platformSettingsPreload).toHaveBeenCalledTimes(1);
    expect(tenantPreload).not.toHaveBeenCalled();
    expect(tenantIndexPreload).not.toHaveBeenCalled();
    expect(loginPreload).not.toHaveBeenCalled();
    expect(createRoot).not.toHaveBeenCalled();

    resolveI18n();
    await Promise.resolve();
    await Promise.resolve();

    expect(createRoot).toHaveBeenCalledWith(rootEl);
    expect(render).toHaveBeenCalledTimes(1);
  });

  it("matches the active tenant leaf route and warms its split loader chunk ahead of component chunks without blindly preloading TenantIndexRoute", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/t/acme/usage");

    const order: string[] = [];
    const render = vi.fn();
    const createRoot = vi.fn(() => ({ render }));
    const appPreload = vi.fn(() => {
      order.push("app");
      return Promise.resolve();
    });
    const tenantPreload = vi.fn(() => {
      order.push("tenant");
      return Promise.resolve();
    });
    const tenantIndexPreload = vi.fn(() => Promise.resolve());
    const usageLoader = vi.fn(() => {
      order.push("usage:loader");
      return Promise.resolve();
    });
    const usagePreload = vi.fn(() => {
      order.push("usage:component");
      return Promise.resolve();
    });

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({
        appPreload,
        tenantPreload,
        tenantIndexPreload,
        usageLoader,
        usagePreload,
      }),
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => true,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n: vi.fn(() => Promise.resolve()),
      routeNamespacesForPath: () => ["common", "nav", "usage"],
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(usageLoader).toHaveBeenCalledWith({ preload: true });
    expect(appPreload).toHaveBeenCalledTimes(1);
    expect(tenantPreload).toHaveBeenCalledTimes(1);
    expect(usagePreload).toHaveBeenCalledTimes(1);
    expect(tenantIndexPreload).not.toHaveBeenCalled();
    expect(order).toEqual(["usage:loader", "app", "tenant", "usage:component"]);
  });

  it("prefers static segments over param routes during boot route matching", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/t/acme/config/custom-images/new");

    const imagesNewPreload = vi.fn(() => Promise.resolve());
    const imageDetailPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot: vi.fn(() => ({ render: vi.fn() })) }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({ imagesNewPreload, imageDetailPreload }),
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => true,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n: vi.fn(() => Promise.resolve()),
      routeNamespacesForPath: () => ["common", "nav", "customImages"],
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(imagesNewPreload).toHaveBeenCalledTimes(1);
    expect(imageDetailPreload).not.toHaveBeenCalled();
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
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({ appPreload, loginPreload }),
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

  it("preloads LoginRoute instead of AppRoute when user is locally logged out", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/t/acme");

    const appPreload = vi.fn(() => Promise.resolve());
    const tenantIndexPreload = vi.fn(() => Promise.resolve());
    const loginPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot: vi.fn(() => ({ render: vi.fn() })) }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => true }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({ appPreload, tenantIndexPreload, loginPreload }),
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => true,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n: vi.fn(() => Promise.resolve()),
      routeNamespacesForPath: () => ["common", "nav", "dashboard"],
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(appPreload).not.toHaveBeenCalled();
    expect(tenantIndexPreload).not.toHaveBeenCalled();
    expect(loginPreload).toHaveBeenCalledTimes(1);
  });

  it("skips boot chunk preloading when navigator.onLine is false", async () => {
    const rootEl = document.createElement("div");
    rootEl.id = "root";
    document.body.appendChild(rootEl);

    window.history.replaceState({}, "", "/admin/t/acme");
    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });

    const appPreload = vi.fn(() => Promise.resolve());
    const tenantIndexPreload = vi.fn(() => Promise.resolve());

    vi.doMock("~/lib/zodCsp", () => ({}));
    vi.doMock("./index.css", () => ({}));
    vi.doMock("react-dom/client", () => ({ createRoot: vi.fn(() => ({ render: vi.fn() })) }));
    vi.doMock("~/App", () => ({ App: () => null }));
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({ appPreload, tenantIndexPreload }),
    }));
    vi.doMock("~/features/auth/session", () => ({
      shouldPrimeBootSession: () => true,
      primeBootSession: vi.fn(),
    }));
    vi.doMock("~/i18n", () => ({
      initI18n: vi.fn(() => Promise.resolve()),
      routeNamespacesForPath: () => ["common", "nav", "dashboard"],
    }));

    await import("./main");
    await Promise.resolve();
    await Promise.resolve();

    expect(appPreload).not.toHaveBeenCalled();
    expect(tenantIndexPreload).not.toHaveBeenCalled();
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
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({
        appPreload,
        tenantPreload,
        tenantIndexPreload,
        tenantIndexPendingPreload,
      }),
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
    vi.doMock("~/features/auth/crossTab", () => ({ isLocallyLoggedOut: () => false }));
    vi.doMock("~/routeTree.gen", () => ({
      routeTree: createMockRouteTree({}),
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
