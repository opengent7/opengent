import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { primeBootSession, shouldPrimeBootSession } from "~/features/auth/session";
import { initI18n, type Namespace, routeNamespacesForPath } from "~/i18n";
import { Route as AppRoute } from "~/routes/_app";
import { Route as TenantRoute } from "~/routes/_app/t/$tenantSlug";
import { Route as TenantIndexRoute } from "~/routes/_app/t/$tenantSlug/index";
import { Route as LoginRoute } from "~/routes/login";

type PreloadableComponent = { preload?: () => Promise<unknown> };

function preloadLazy(component: unknown): void {
  const preload = (component as PreloadableComponent | undefined)?.preload;
  if (typeof preload === "function") {
    void Promise.resolve()
      .then(() => preload())
      .catch(() => undefined);
  }
}

function preloadRoute(route: {
  options?: { component?: unknown; pendingComponent?: unknown };
}): void {
  preloadLazy(route.options?.component);
  preloadLazy(route.options?.pendingComponent);
}

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

const pathname = window.location.pathname;
const bootNamespaces = Array.from(
  new Set<Namespace>(["common", ...routeNamespacesForPath(pathname)]),
);
const normalizedPath = pathname.replace(/\/+$/, "");

const shouldPrime = shouldPrimeBootSession(pathname, window.location.search);
if (shouldPrime) {
  primeBootSession();
}

const i18nReady = initI18n(undefined, bootNamespaces);

if (normalizedPath === "/admin/login" || normalizedPath === "/login") {
  preloadRoute(LoginRoute);
}

const mountApp = () => {
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
  if (shouldPrime && bootNamespaces.includes("nav")) {
    preloadRoute(AppRoute);
    if (/^(?:\/admin)?\/t\/[^/]+(?:\/|$)/.test(normalizedPath)) {
      preloadRoute(TenantRoute);
    }
    if (/^(?:\/admin)?\/t\/[^/]+$/.test(normalizedPath)) {
      preloadRoute(TenantIndexRoute);
    }
  }
};

// external: Vite/Rolldown pulls lazy route chunks into the initial preload graph when top-level await is used here.
void i18nReady.then(mountApp, mountApp);
