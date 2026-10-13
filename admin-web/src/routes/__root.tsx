import { createRootRouteWithContext, Link, Outlet } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "~/components/ui/empty";
import type { RouterContext } from "~/router";

export const Route = createRootRouteWithContext<RouterContext>()({
  component: Outlet,
  notFoundComponent: NotFound,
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
        <Button variant="outline" render={<Link to="/" />}>
          {t("actions.backHome")}
        </Button>
      </EmptyContent>
    </Empty>
  );
}
