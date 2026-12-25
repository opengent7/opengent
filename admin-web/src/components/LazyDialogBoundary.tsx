import { type ComponentType, createElement, useEffect, useState } from "react";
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

export type LazyDialogLoader<P extends object> = () => Promise<{ default: ComponentType<P> }>;

const resolvedCache = new WeakMap<object, unknown>();

function LazyDialogLoading({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation("common");
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-md" aria-busy="true">
        <DialogHeader>
          <DialogTitle>{t("status.loading")}</DialogTitle>
        </DialogHeader>
        <div className="flex flex-col gap-3">
          <Skeleton className="h-9 w-full" />
          <Skeleton className="h-9 w-full" />
          <Skeleton className="h-16 w-full" />
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t("actions.cancel")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function LazyDialogError({
  error,
  onRetry,
  onClose,
}: {
  error: unknown;
  onRetry: () => void;
  onClose: () => void;
}) {
  const { t } = useTranslation("common");
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("table.loadFailed")}</DialogTitle>
        </DialogHeader>
        <ErrorAlert error={error} />
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t("actions.cancel")}
          </Button>
          <Button type="button" onClick={onRetry}>
            {t("actions.retry")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type LazyDialogBoundaryProps<P extends object> = {
  load: LazyDialogLoader<P>;
  componentProps: P;
  onClose: () => void;
};

export function LazyDialogBoundary<P extends object>({
  load,
  componentProps,
  onClose,
}: LazyDialogBoundaryProps<P>) {
  const cached = resolvedCache.get(load) as ComponentType<P> | undefined;
  const [state, setState] = useState<{
    load: LazyDialogLoader<P>;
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
    if (currentComp || currentError !== null) return;
    let cancelled = false;
    void load().then(
      (mod) => {
        resolvedCache.set(load, mod.default);
        if (!cancelled) {
          setState({ load, attempt, Comp: mod.default, error: null });
        }
      },
      (err: unknown) => {
        if (!cancelled) {
          setState({ load, attempt, Comp: null, error: err });
        }
      },
    );
    return () => {
      cancelled = true;
    };
  }, [attempt, currentComp, currentError, load]);

  if (currentError !== null) {
    return (
      <LazyDialogError
        error={currentError}
        onRetry={() => setState({ load, attempt: attempt + 1, Comp: null, error: null })}
        onClose={onClose}
      />
    );
  }
  if (!currentComp) {
    return <LazyDialogLoading onClose={onClose} />;
  }
  return createElement(currentComp, componentProps);
}
