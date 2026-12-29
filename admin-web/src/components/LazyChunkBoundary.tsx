import {
  type ComponentType,
  createElement,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useState,
  useSyncExternalStore,
} from "react";

import { ErrorAlert } from "~/components/ErrorAlert";

export type LazyChunkLoader<P extends object> = () => Promise<{ default: ComponentType<P> }>;

type LazyChunkInterceptor = (
  load: LazyChunkLoader<never>,
) => Promise<{ default: ComponentType<never> }> | null;

type BoundaryState =
  | { readonly status: "loading"; readonly load: object; readonly attempt: number }
  | {
      readonly status: "error";
      readonly load: object;
      readonly attempt: number;
      readonly error: unknown;
    };

let resolvedCache = new WeakMap<object, ComponentType<never>>();
let inflightCache = new WeakMap<object, Promise<{ default: ComponentType<never> }>>();
let resolvedVersions = new WeakMap<object, number>();
let loaderListeners = new WeakMap<object, Set<() => void>>();
let testLoadInterceptor: LazyChunkInterceptor | null = null;

const REACT_MEMO_TYPE = Symbol.for("react.memo");
const REACT_FORWARD_REF_TYPE = Symbol.for("react.forward_ref");
const REACT_LAZY_TYPE = Symbol.for("react.lazy");

function isValidComponentExport(value: unknown, depth = 0): value is ComponentType<never> {
  if (typeof value === "function") return true;
  if (typeof value !== "object" || value === null || depth > 4) return false;
  const record = value as {
    $$typeof?: unknown;
    type?: unknown;
    compare?: unknown;
    render?: unknown;
    _init?: unknown;
    _payload?: unknown;
  };
  if (record.$$typeof === REACT_MEMO_TYPE) {
    return (
      (record.compare === null || typeof record.compare === "function") &&
      isValidComponentExport(record.type, depth + 1)
    );
  }
  if (record.$$typeof === REACT_FORWARD_REF_TYPE) {
    return typeof record.render === "function";
  }
  if (record.$$typeof === REACT_LAZY_TYPE) {
    const payload = record._payload;
    if (typeof record._init !== "function" || typeof payload !== "object" || payload === null) {
      return false;
    }
    const status = (payload as { _status?: unknown })._status;
    const result = (payload as { _result?: unknown })._result;
    if (status === -1) {
      return typeof result === "function";
    }
    if (status === 0) {
      return (
        typeof result === "object" &&
        result !== null &&
        typeof (result as { then?: unknown }).then === "function"
      );
    }
    if (status === 1) {
      return (
        typeof result === "object" &&
        result !== null &&
        isValidComponentExport((result as { default?: unknown }).default, depth + 1)
      );
    }
    return false;
  }
  return false;
}

function normalizeChunkError(err: unknown): unknown {
  if (err === null || err === undefined || err === "" || err === false || err === 0) {
    return new Error("Failed to load chunk");
  }
  return err;
}

function notifyLoaderListeners(load: object): void {
  const listeners = loaderListeners.get(load);
  if (!listeners) return;
  for (const listener of Array.from(listeners)) {
    listener();
  }
}

function subscribeLazyChunk(load: object, listener: () => void): () => void {
  let listeners = loaderListeners.get(load);
  if (!listeners) {
    listeners = new Set();
    loaderListeners.set(load, listeners);
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function getLazyChunkVersion(load: object): number {
  return resolvedVersions.get(load) ?? 0;
}

function getServerLazyChunkVersion(): number {
  return 0;
}

export function setLazyChunkInterceptorForTest(interceptor: LazyChunkInterceptor | null): void {
  testLoadInterceptor = interceptor;
}

export function clearLazyChunkCacheForTest(): void {
  resolvedCache = new WeakMap();
  inflightCache = new WeakMap();
  resolvedVersions = new WeakMap();
  loaderListeners = new WeakMap();
}

export function loadLazyChunk<P extends object>(
  load: LazyChunkLoader<P>,
): Promise<{ default: ComponentType<P> }> {
  const cached = resolvedCache.get(load) as ComponentType<P> | undefined;
  if (cached) {
    return Promise.resolve({ default: cached });
  }
  const existing = inflightCache.get(load) as Promise<{ default: ComponentType<P> }> | undefined;
  if (existing) {
    return existing;
  }

  let rawPromise: Promise<{ default: ComponentType<P> }>;
  try {
    const intercepted = testLoadInterceptor?.(load as LazyChunkLoader<never>) as Promise<{
      default: ComponentType<P>;
    }> | null;
    rawPromise = Promise.resolve(intercepted ?? load());
  } catch (err: unknown) {
    rawPromise = Promise.reject(err);
  }

  const currentInflight = inflightCache;
  const currentResolved = resolvedCache;
  const currentVersions = resolvedVersions;

  const request = rawPromise
    .then((mod) => {
      const exported = mod?.default;
      if (!isValidComponentExport(exported)) {
        throw new Error("Invalid default export in lazy chunk");
      }
      if (currentInflight === inflightCache && currentInflight.get(load) === request) {
        currentResolved.set(load, exported);
        currentVersions.set(load, (currentVersions.get(load) ?? 0) + 1);
        currentInflight.delete(load);
        notifyLoaderListeners(load);
      }
      return { default: exported as ComponentType<P> };
    })
    .catch((err: unknown) => {
      if (currentInflight === inflightCache && currentInflight.get(load) === request) {
        currentInflight.delete(load);
      }
      throw normalizeChunkError(err);
    });

  inflightCache.set(load, request as Promise<{ default: ComponentType<never> }>);
  return request;
}

type LazyChunkBoundaryProps<P extends object> = {
  load: LazyChunkLoader<P>;
  componentProps: P;
  fallback: ReactNode;
  renderError?: (error: unknown, onRetry: () => void) => ReactNode;
};

export function LazyChunkBoundary<P extends object>({
  load,
  componentProps,
  fallback,
  renderError,
}: LazyChunkBoundaryProps<P>) {
  const resolvedVersion = useSyncExternalStore(
    (listener) => subscribeLazyChunk(load, listener),
    () => getLazyChunkVersion(load),
    getServerLazyChunkVersion,
  );
  const currentComp =
    resolvedVersion > 0 ? (resolvedCache.get(load) as ComponentType<P> | undefined) : undefined;

  const [state, setState] = useState<BoundaryState>(() => ({
    status: "loading",
    load,
    attempt: 0,
  }));

  const activeState: BoundaryState =
    state.load === load ? state : { status: "loading", load, attempt: 0 };

  useEffect(() => {
    if (currentComp || activeState.status === "error") return undefined;
    let cancelled = false;
    void loadLazyChunk(load).catch((err: unknown) => {
      if (!cancelled) {
        setState({ status: "error", load, attempt: activeState.attempt, error: err });
      }
    });
    return () => {
      cancelled = true;
    };
  }, [activeState.attempt, activeState.status, currentComp, load]);

  useLayoutEffect(() => {
    if (currentComp || activeState.status !== "error" || typeof window === "undefined") {
      return undefined;
    }
    const onOnline = () => {
      setState({ status: "loading", load, attempt: activeState.attempt + 1 });
    };
    window.addEventListener("online", onOnline);
    return () => {
      window.removeEventListener("online", onOnline);
    };
  }, [activeState.attempt, activeState.status, currentComp, load]);

  if (currentComp) {
    return createElement(currentComp, componentProps);
  }

  const retry = () => {
    setState({ status: "loading", load, attempt: activeState.attempt + 1 });
  };

  if (activeState.status === "error") {
    return renderError ? (
      renderError(activeState.error, retry)
    ) : (
      <ErrorAlert error={activeState.error} onRetry={retry} />
    );
  }

  return fallback;
}
