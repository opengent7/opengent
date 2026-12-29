import {
  type ComponentType,
  createElement,
  type ReactNode,
  Suspense,
  useEffect,
  useState,
  useSyncExternalStore,
} from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Skeleton } from "~/components/ui/skeleton";
import { ensureNamespaces, i18n as appI18n, type Namespace } from "~/i18n";

export type LazyPanelLoader<P extends object> = () => Promise<{ default: ComponentType<P> }>;

const REACT_MEMO_TYPE = Symbol.for("react.memo");
const REACT_FORWARD_REF_TYPE = Symbol.for("react.forward_ref");
const REACT_LAZY_TYPE = Symbol.for("react.lazy");
const MAX_COMPONENT_VALIDATION_DEPTH = 8;

const resolvedCache = new WeakMap<object, unknown>();
const inflightCache = new WeakMap<object, Promise<unknown>>();
const resolvedListeners = new WeakMap<object, Set<() => void>>();

function subscribeResolved(load: object, onStoreChange: () => void): () => void {
  let set = resolvedListeners.get(load);
  if (!set) {
    set = new Set();
    resolvedListeners.set(load, set);
  }
  set.add(onStoreChange);
  return () => {
    set.delete(onStoreChange);
    if (set.size === 0) {
      resolvedListeners.delete(load);
    }
  };
}

function notifyResolved(load: object): void {
  const set = resolvedListeners.get(load);
  if (!set) return;
  for (const listener of Array.from(set)) {
    listener();
  }
}

function normalizeChunkError(err: unknown): unknown {
  if (!err) {
    return new Error("Failed to load component chunk");
  }
  return err;
}

function isValidComponentExport(val: unknown, depth = 0): boolean {
  if (depth > MAX_COMPONENT_VALIDATION_DEPTH) return false;
  if (typeof val === "function") return true;
  if (typeof val !== "object" || val === null) return false;

  const record = val as Record<string, unknown>;
  const typeTag = record.$$typeof;

  if (typeTag === REACT_MEMO_TYPE) {
    const validCompare = record.compare === null || typeof record.compare === "function";
    return validCompare && isValidComponentExport(record.type, depth + 1);
  }

  if (typeTag === REACT_FORWARD_REF_TYPE) {
    return typeof record.render === "function";
  }

  if (typeTag === REACT_LAZY_TYPE) {
    if (typeof record._init !== "function") return false;
    const payload = record._payload;
    if (typeof payload !== "object" || payload === null) return false;
    const payloadRec = payload as Record<string, unknown>;
    const status = payloadRec._status;
    if (status === -1) {
      return typeof payloadRec._result === "function";
    }
    if (status === 0) {
      const result = payloadRec._result;
      return (
        typeof result === "object" &&
        result !== null &&
        typeof (result as Record<string, unknown>).then === "function"
      );
    }
    if (status === 1) {
      const result = payloadRec._result;
      return (
        typeof result === "object" &&
        result !== null &&
        isValidComponentExport((result as Record<string, unknown>).default, depth + 1)
      );
    }
    return false;
  }

  return false;
}

function loadLazyComponent<P extends object>(load: LazyPanelLoader<P>): Promise<ComponentType<P>> {
  const cached = resolvedCache.get(load) as ComponentType<P> | undefined;
  if (cached !== undefined) {
    return Promise.resolve(cached);
  }

  const existing = inflightCache.get(load) as Promise<ComponentType<P>> | undefined;
  if (existing) {
    return existing;
  }

  let rawPromise: Promise<{ default: ComponentType<P> }>;
  try {
    rawPromise = load();
  } catch (err) {
    rawPromise = Promise.reject(err);
  }

  const tracked: Promise<ComponentType<P>> = Promise.resolve(rawPromise)
    .then((mod) => {
      if (
        typeof mod !== "object" ||
        mod === null ||
        !isValidComponentExport((mod as { default?: unknown }).default)
      ) {
        throw new Error("Invalid lazy component module export");
      }
      const comp = mod.default;
      resolvedCache.set(load, comp);
      notifyResolved(load);
      return comp;
    })
    .catch((err: unknown) => {
      throw normalizeChunkError(err);
    })
    .finally(() => {
      if (inflightCache.get(load) === tracked) {
        inflightCache.delete(load);
      }
    });

  void tracked.catch(() => undefined);
  inflightCache.set(load, tracked);
  return tracked;
}

function invokeEnsureNamespaces(lang: string, nsKey: string): Promise<void> {
  if (nsKey === "") return Promise.resolve();
  const namespaces = nsKey.split(",") as Namespace[];
  if (namespaces.every((ns) => appI18n.hasResourceBundle(lang, ns))) {
    return Promise.resolve();
  }
  try {
    return Promise.resolve(ensureNamespaces(namespaces));
  } catch (err) {
    return Promise.reject(err);
  }
}

type LoadState<P extends object> =
  | { status: "loading"; load: LazyPanelLoader<P>; lang: string; nsKey: string; attempt: number }
  | { status: "ready"; load: LazyPanelLoader<P>; lang: string; nsKey: string; attempt: number }
  | {
      status: "error";
      load: LazyPanelLoader<P>;
      lang: string;
      nsKey: string;
      attempt: number;
      error: unknown;
    };

type LazyResourceResult<P extends object> =
  | { status: "loading" }
  | { status: "error"; error: unknown; retry: () => void }
  | { status: "ready"; Comp: ComponentType<P> };

function useLazyResource<P extends object>(
  load: LazyPanelLoader<P>,
  namespaces?: readonly Namespace[],
): LazyResourceResult<P> {
  const { i18n } = useTranslation();
  const lang = i18n.resolvedLanguage ?? i18n.language;
  const nsKey = namespaces ? namespaces.join(",") : "";
  const cached = useSyncExternalStore(
    (onStoreChange) => subscribeResolved(load, onStoreChange),
    () => resolvedCache.get(load) as ComponentType<P> | undefined,
    () => resolvedCache.get(load) as ComponentType<P> | undefined,
  );
  const hasAllNamespaces =
    !namespaces || namespaces.every((ns) => i18n.hasResourceBundle(lang, ns));

  const [state, setState] = useState<LoadState<P>>(() => ({
    status: cached !== undefined && hasAllNamespaces ? "ready" : "loading",
    load,
    lang,
    nsKey,
    attempt: 0,
  }));

  const sameRequest = state.load === load && state.lang === lang && state.nsKey === nsKey;
  const attempt = sameRequest ? state.attempt : 0;
  const nsReady = hasAllNamespaces || (sameRequest && state.status === "ready");
  const isReady = cached !== undefined && nsReady;
  const isError = !isReady && sameRequest && state.status === "error";

  useEffect(() => {
    if (isReady || isError) return;
    let cancelled = false;
    const modPromise = loadLazyComponent(load);
    const nsPromise = invokeEnsureNamespaces(lang, nsKey);

    void Promise.all([modPromise, nsPromise]).then(
      () => {
        if (!cancelled) {
          setState({ status: "ready", load, lang, nsKey, attempt });
        }
      },
      (err: unknown) => {
        if (!cancelled) {
          setState({
            status: "error",
            load,
            lang,
            nsKey,
            attempt,
            error: normalizeChunkError(err),
          });
        }
      },
    );

    return () => {
      cancelled = true;
    };
  }, [attempt, isError, isReady, lang, load, nsKey]);

  if (isReady) {
    return { status: "ready", Comp: cached };
  }

  if (isError) {
    return {
      status: "error",
      error: state.error,
      retry: () =>
        setState({
          status: "loading",
          load,
          lang,
          nsKey,
          attempt: attempt + 1,
        }),
    };
  }

  return { status: "loading" };
}

type LazyPanelBoundaryProps<P extends object> = {
  load: LazyPanelLoader<P>;
  componentProps: P;
  namespaces?: readonly Namespace[];
  fallback?: ReactNode;
};

export function LazyPanelBoundary<P extends object>({
  load,
  componentProps,
  namespaces,
  fallback,
}: LazyPanelBoundaryProps<P>) {
  const resource = useLazyResource(load, namespaces);
  const resolvedFallback = fallback !== undefined ? fallback : <Skeleton className="h-48 w-full" />;

  if (resource.status === "error") {
    return <ErrorAlert error={resource.error} onRetry={resource.retry} />;
  }

  if (resource.status === "loading") {
    return resolvedFallback;
  }

  return (
    <Suspense fallback={resolvedFallback}>{createElement(resource.Comp, componentProps)}</Suspense>
  );
}

type LazyDeferredDialogProps<P extends object> = {
  load: LazyPanelLoader<P>;
  componentProps: P;
  namespaces?: readonly Namespace[];
  onClose: () => void;
};

export function LazyDeferredDialog<P extends object>({
  load,
  componentProps,
  namespaces,
  onClose,
}: LazyDeferredDialogProps<P>) {
  const { t } = useTranslation("common");
  const resource = useLazyResource(load, namespaces);

  if (resource.status === "error") {
    return (
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("table.loadFailed")}</DialogTitle>
          </DialogHeader>
          <ErrorAlert error={resource.error} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              {t("actions.cancel")}
            </Button>
            <Button type="button" onClick={resource.retry}>
              {t("actions.retry")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  if (resource.status === "loading") {
    return null;
  }

  return <Suspense fallback={null}>{createElement(resource.Comp, componentProps)}</Suspense>;
}
