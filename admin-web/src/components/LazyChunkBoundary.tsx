import { type ComponentType, createElement, type ReactNode, useEffect, useState } from "react";

import { ErrorAlert } from "~/components/ErrorAlert";

export type LazyChunkLoader<P extends object> = () => Promise<{ default: ComponentType<P> }>;

type LazyChunkInterceptor = (
  load: LazyChunkLoader<never>,
) => Promise<{ default: ComponentType<never> }> | null;

const resolvedCache = new Map<object, unknown>();
let testLoadInterceptor: LazyChunkInterceptor | null = null;

export function setLazyChunkInterceptorForTest(interceptor: LazyChunkInterceptor | null): void {
  testLoadInterceptor = interceptor;
}

export function clearLazyChunkCacheForTest(): void {
  resolvedCache.clear();
}

export function invokeLazyChunkLoader<P extends object>(
  load: LazyChunkLoader<P>,
): Promise<{ default: ComponentType<P> }> {
  let pending: Promise<{ default: ComponentType<P> }>;
  try {
    const intercepted = testLoadInterceptor?.(load as LazyChunkLoader<never>) as Promise<{
      default: ComponentType<P>;
    }> | null;
    pending = Promise.resolve(intercepted ?? load());
  } catch (err: unknown) {
    return Promise.reject(err);
  }
  return pending.then((mod) => {
    if (!mod?.default) {
      throw new Error("Missing default export in lazy chunk");
    }
    resolvedCache.set(load, mod.default);
    return mod;
  });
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
  const cached = resolvedCache.get(load) as ComponentType<P> | undefined;
  const [state, setState] = useState<{
    load: LazyChunkLoader<P>;
    attempt: number;
    Comp: ComponentType<P> | null;
    error: unknown;
  }>(() => ({
    load,
    attempt: 0,
    Comp: cached ?? null,
    error: null,
  }));

  const currentComp = cached ?? (state.load === load ? state.Comp : null);
  const currentError = currentComp ? null : state.load === load ? state.error : null;
  const attempt = state.load === load ? state.attempt : 0;

  useEffect(() => {
    if (currentComp || currentError !== null) return undefined;
    let cancelled = false;
    void invokeLazyChunkLoader(load)
      .then((mod) => {
        if (!cancelled) {
          setState({ load, attempt, Comp: mod.default, error: null });
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setState({ load, attempt, Comp: null, error: err });
        }
      });
    return () => {
      cancelled = true;
    };
  }, [attempt, currentComp, currentError, load]);

  useEffect(() => {
    if (currentComp || currentError === null || typeof window === "undefined") {
      return undefined;
    }
    const onOnline = () => {
      setState({ load, attempt: attempt + 1, Comp: null, error: null });
    };
    window.addEventListener("online", onOnline);
    return () => {
      window.removeEventListener("online", onOnline);
    };
  }, [attempt, currentComp, currentError, load]);

  const retry = () => {
    setState({ load, attempt: attempt + 1, Comp: null, error: null });
  };

  if (currentError !== null) {
    return renderError ? (
      renderError(currentError, retry)
    ) : (
      <ErrorAlert error={currentError} onRetry={retry} />
    );
  }
  if (!currentComp) {
    return fallback;
  }
  return createElement(currentComp, componentProps);
}
