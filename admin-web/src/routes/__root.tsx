import { createRootRouteWithContext, Link, Outlet, useRouter } from "@tanstack/react-router";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "~/components/ui/empty";
import { ensureNamespaces, routeNamespacesForPath } from "~/i18n";
import type { RouterContext } from "~/router";

export const Route = createRootRouteWithContext<RouterContext>()({
  beforeLoad: ({ location }) => {
    void ensureNamespaces(routeNamespacesForPath(location.pathname)).catch(() => undefined);
  },
  loader: ({ location }) => ensureNamespaces(routeNamespacesForPath(location.pathname)),
  component: Outlet,
  notFoundComponent: NotFound,
  errorComponent: RootError,
});

function NotFound() {
  const { t } = useTranslation();
  return (
    <Empty className="min-h-svh">
      <EmptyHeader>
        <EmptyTitle>404</EmptyTitle>
        <EmptyDescription>{t("errors.notFound")}</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Button variant="outline" nativeButton={false} render={<Link to="/" />}>
          {t("actions.backHome")}
        </Button>
      </EmptyContent>
    </Empty>
  );
}

type RootErrorProps = { error: unknown; reset: () => void };

function isRecoverableOfflineError(error: unknown): boolean {
  if (typeof navigator !== "undefined" && navigator.onLine === false) return true;
  if (error instanceof TypeError) return true;
  if (error instanceof Error) {
    return /dynamically imported module|importing a module script failed|preload css|network offline|failed to fetch/i.test(
      error.message,
    );
  }
  return false;
}

function RootError({ error, reset }: RootErrorProps) {
  const { t } = useTranslation();
  const router = useRouter();
  const retry = () => {
    void router.invalidate().finally(reset);
  };

  useEffect(() => {
    if (!isRecoverableOfflineError(error)) return;
    const onOnline = () => {
      void router.invalidate().finally(reset);
    };
    window.addEventListener("online", onOnline);
    return () => window.removeEventListener("online", onOnline);
  }, [error, reset, router]);

  return (
    <Empty className="min-h-svh">
      <EmptyHeader>
        <EmptyTitle>{t("errors.unexpected")}</EmptyTitle>
      </EmptyHeader>
      <EmptyContent className="max-w-md">
        <ErrorAlert error={error} />
        <Button variant="outline" onClick={retry}>
          {t("actions.retry")}
        </Button>
      </EmptyContent>
    </Empty>
  );
}
