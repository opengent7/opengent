import { type ComponentType, createElement, type ReactNode, useEffect, useState } from "react";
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
import { ensureNamespaces, type Namespace } from "~/i18n";

export type LazyPanelLoader<P extends object> = () => Promise<{ default: ComponentType<P> }>;

const resolvedPanelCache = new WeakMap<object, unknown>();

function invokeLoader<P extends object>(
  currentComp: ComponentType<P> | null,
  load: LazyPanelLoader<P>,
): Promise<{ default: ComponentType<P> }> {
  if (currentComp) return Promise.resolve({ default: currentComp });
  try {
    return load();
  } catch (err) {
    return Promise.reject(err);
  }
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
  const { i18n } = useTranslation();
  const lang = i18n.resolvedLanguage ?? i18n.language;
  const cached = resolvedPanelCache.get(load) as ComponentType<P> | undefined;
  const hasAllNamespaces =
    !namespaces || namespaces.every((ns) => i18n.hasResourceBundle(lang, ns));

  const [state, setState] = useState<{
    load: LazyPanelLoader<P>;
    lang: string;
    attempt: number;
    Comp: ComponentType<P> | null;
    nsReady: boolean;
    error: unknown;
  }>(() => ({
    load,
    lang,
    attempt: 0,
    Comp: cached ?? null,
    nsReady: hasAllNamespaces,
    error: null,
  }));

  const sameRequest = state.load === load && state.lang === lang;
  const currentComp = cached ?? (sameRequest ? state.Comp : null);
  const currentNsReady = hasAllNamespaces || (sameRequest && state.nsReady);
  const currentError = currentComp && currentNsReady ? null : sameRequest ? state.error : null;
  const attempt = sameRequest ? state.attempt : 0;

  useEffect(() => {
    if ((currentComp && currentNsReady) || currentError !== null) return;
    let cancelled = false;
    const modPromise = invokeLoader(currentComp, load);
    const nsPromise =
      currentNsReady || !namespaces || namespaces.length === 0
        ? Promise.resolve()
        : ensureNamespaces(namespaces);

    void Promise.all([modPromise, nsPromise]).then(
      ([mod]) => {
        resolvedPanelCache.set(load, mod.default);
        if (!cancelled) {
          setState({
            load,
            lang,
            attempt,
            Comp: mod.default,
            nsReady: true,
            error: null,
          });
        }
      },
      (err: unknown) => {
        if (!cancelled) {
          setState({
            load,
            lang,
            attempt,
            Comp: currentComp,
            nsReady: currentNsReady,
            error: err,
          });
        }
      },
    );

    return () => {
      cancelled = true;
    };
  }, [attempt, currentComp, currentError, currentNsReady, lang, load, namespaces]);

  if (currentError !== null) {
    return (
      <ErrorAlert
        error={currentError}
        onRetry={() =>
          setState({
            load,
            lang,
            attempt: attempt + 1,
            Comp: cached ?? null,
            nsReady: hasAllNamespaces,
            error: null,
          })
        }
      />
    );
  }

  if (!currentComp || !currentNsReady) {
    return fallback !== undefined ? fallback : <Skeleton className="h-48 w-full" />;
  }

  return createElement(currentComp, componentProps);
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
  const { t, i18n } = useTranslation("common");
  const lang = i18n.resolvedLanguage ?? i18n.language;
  const cached = resolvedPanelCache.get(load) as ComponentType<P> | undefined;
  const hasAllNamespaces =
    !namespaces || namespaces.every((ns) => i18n.hasResourceBundle(lang, ns));

  const [state, setState] = useState<{
    load: LazyPanelLoader<P>;
    lang: string;
    attempt: number;
    Comp: ComponentType<P> | null;
    nsReady: boolean;
    error: unknown;
  }>(() => ({
    load,
    lang,
    attempt: 0,
    Comp: cached ?? null,
    nsReady: hasAllNamespaces,
    error: null,
  }));

  const sameRequest = state.load === load && state.lang === lang;
  const currentComp = cached ?? (sameRequest ? state.Comp : null);
  const currentNsReady = hasAllNamespaces || (sameRequest && state.nsReady);
  const currentError = currentComp && currentNsReady ? null : sameRequest ? state.error : null;
  const attempt = sameRequest ? state.attempt : 0;

  useEffect(() => {
    if ((currentComp && currentNsReady) || currentError !== null) return;
    let cancelled = false;
    const modPromise = invokeLoader(currentComp, load);
    const nsPromise =
      currentNsReady || !namespaces || namespaces.length === 0
        ? Promise.resolve()
        : ensureNamespaces(namespaces);

    void Promise.all([modPromise, nsPromise]).then(
      ([mod]) => {
        resolvedPanelCache.set(load, mod.default);
        if (!cancelled) {
          setState({
            load,
            lang,
            attempt,
            Comp: mod.default,
            nsReady: true,
            error: null,
          });
        }
      },
      (err: unknown) => {
        if (!cancelled) {
          setState({
            load,
            lang,
            attempt,
            Comp: currentComp,
            nsReady: currentNsReady,
            error: err,
          });
        }
      },
    );

    return () => {
      cancelled = true;
    };
  }, [attempt, currentComp, currentError, currentNsReady, lang, load, namespaces]);

  if (currentError !== null) {
    return (
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("table.loadFailed")}</DialogTitle>
          </DialogHeader>
          <ErrorAlert error={currentError} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              {t("actions.cancel")}
            </Button>
            <Button
              type="button"
              onClick={() =>
                setState({
                  load,
                  lang,
                  attempt: attempt + 1,
                  Comp: cached ?? null,
                  nsReady: hasAllNamespaces,
                  error: null,
                })
              }
            >
              {t("actions.retry")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  if (!currentComp || !currentNsReady) {
    return null;
  }

  return createElement(currentComp, componentProps);
}
