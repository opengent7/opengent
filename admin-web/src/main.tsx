import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { isLocallyLoggedOut } from "~/features/auth/crossTab";
import { primeBootSession, shouldPrimeBootSession } from "~/features/auth/session";
import { initI18n, type Namespace, routeNamespacesForPath } from "~/i18n";
import { routeTree } from "~/routeTree.gen";

type PreloadableComponent = { preload?: () => Promise<unknown> };

export type BootRouteNode = {
  id?: string;
  options?: {
    id?: string;
    path?: string;
    preloadStaleTime?: number;
    loader?: unknown;
    component?: unknown;
    pendingComponent?: unknown;
  };
  children?: readonly BootRouteNode[] | Record<string, BootRouteNode> | undefined;
};

function isOffline(): boolean {
  return typeof navigator !== "undefined" && navigator.onLine === false;
}

function preloadLazy(component: unknown): void {
  if (isOffline()) return;
  const preload = (component as PreloadableComponent | undefined)?.preload;
  if (typeof preload === "function") {
    void Promise.resolve()
      .then(() => preload())
      .catch(() => undefined);
  }
}

function preloadLoaderChunk(route: BootRouteNode): void {
  if (isOffline()) return;
  const opts = route.options;
  if (opts?.preloadStaleTime !== 0 || typeof opts.loader !== "function") return;
  void Promise.resolve()
    .then(() => (opts.loader as (args: { preload: true }) => unknown)({ preload: true }))
    .catch(() => undefined);
}

function preloadRoute(route: BootRouteNode): void {
  preloadLazy(route.options?.component);
  preloadLazy(route.options?.pendingComponent);
}

function normalizeBootPath(pathname: string): string {
  let p = pathname || "/";
  if (p === "/admin" || p === "/admin/") return "/";
  if (p.startsWith("/admin/")) p = p.slice("/admin".length) || "/";
  if (p.length > 1 && p.endsWith("/")) p = p.slice(0, -1);
  return p || "/";
}

function routeChildrenOf(node: BootRouteNode): BootRouteNode[] {
  const raw = node.children;
  if (!raw) return [];
  return Array.isArray(raw) ? [...raw] : Object.values(raw);
}

function routePatternSegments(node: BootRouteNode): {
  segments: string[];
  isIndex: boolean;
  isPathless: boolean;
} {
  const rawPath = node.options?.path;
  if (rawPath === undefined) {
    return { segments: [], isIndex: false, isPathless: true };
  }
  const segments = rawPath.split("/").filter(Boolean);
  return {
    segments,
    isIndex: rawPath === "/" || rawPath.endsWith("/"),
    isPathless: false,
  };
}

function candidateRank(node: BootRouteNode): number {
  const { segments, isIndex, isPathless } = routePatternSegments(node);
  if (isPathless) return 3;
  if (isIndex && segments.length === 0) return 0;
  const hasParam = segments.some((s) => s.startsWith("$"));
  return hasParam ? 2 : 1;
}

function matchFromChildren(
  node: BootRouteNode,
  segments: readonly string[],
  cursor: number,
): BootRouteNode[] | null {
  const children = routeChildrenOf(node).sort((a, b) => {
    const rankDiff = candidateRank(a) - candidateRank(b);
    if (rankDiff !== 0) return rankDiff;
    return routePatternSegments(b).segments.length - routePatternSegments(a).segments.length;
  });

  for (const child of children) {
    const { segments: pat, isIndex, isPathless } = routePatternSegments(child);
    if (cursor + pat.length > segments.length) continue;

    let matched = true;
    for (let i = 0; i < pat.length; i += 1) {
      const expected = pat[i]!;
      const actual = segments[cursor + i]!;
      if (!expected.startsWith("$") && expected !== actual) {
        matched = false;
        break;
      }
    }
    if (!matched) continue;

    const nextCursor = cursor + pat.length;
    if (isIndex) {
      if (nextCursor === segments.length) {
        return [child];
      }
      continue;
    }

    const nested = matchFromChildren(child, segments, nextCursor);
    if (nested) {
      return [child, ...nested];
    }

    if (!isPathless && nextCursor === segments.length) {
      return [child];
    }
  }
  return null;
}

export function matchBootRoutes(tree: BootRouteNode, pathname: string): BootRouteNode[] {
  const appPath = normalizeBootPath(pathname);
  const segments = appPath.split("/").filter(Boolean);
  return matchFromChildren(tree, segments, 0) ?? [];
}

function preloadMatchedBootRoutes(pathname: string, shouldPrime: boolean): void {
  if (isOffline()) return;
  const rootNode = routeTree as unknown as BootRouteNode;
  const matched = matchBootRoutes(rootNode, pathname);
  if (matched.length === 0) return;

  const isAppMatch = (matched[0]?.options?.id ?? matched[0]?.id) === "/_app";
  if (isAppMatch) {
    if (!shouldPrime) return;
    if (isLocallyLoggedOut()) {
      for (const route of matchBootRoutes(rootNode, "/login")) {
        preloadRoute(route);
      }
      return;
    }
  }

  for (const route of matched) {
    preloadLoaderChunk(route);
  }
  for (const route of matched) {
    preloadRoute(route);
  }
}

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

const pathname = window.location.pathname;
const bootNamespaces = Array.from(
  new Set<Namespace>(["common", ...routeNamespacesForPath(pathname)]),
);

const shouldPrime = shouldPrimeBootSession(pathname, window.location.search);
if (shouldPrime) {
  primeBootSession({ pathname });
}

const i18nReady = initI18n(undefined, bootNamespaces);

preloadMatchedBootRoutes(pathname, shouldPrime);

const mountApp = () => {
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
};

// external: Vite/Rolldown pulls lazy route chunks into the initial preload graph when top-level await is used here.
void i18nReady.then(mountApp, mountApp);
