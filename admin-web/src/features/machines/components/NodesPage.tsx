import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { useCan } from "~/features/access/useCan";
import { sandboxDriversQuery, targetsQuery, useAllNodes } from "~/features/machines/api";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { isReadOnlyPool } from "~/features/machines/pool";
import {
  enabledSandboxCapabilities,
  sandboxDriverDisplayName,
} from "~/features/machines/sandboxCapabilities";

type NodesPageProps = { tenant: string };

export function NodesPage({ tenant }: NodesPageProps) {
  const { t, i18n } = useTranslation(["machines", "nav"]);
  const canViewInstances = useCan("instances.view");
  const targets = useQuery(targetsQuery(tenant));
  const ownTargets = targets.data?.items.filter((x) => !isReadOnlyPool(x, tenant));
  const sandboxTargets = (ownTargets ?? []).filter((x) => x.type === "sandbox");
  const driversQuery = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: sandboxTargets.length > 0,
    retry: false,
  });
  const all = useAllNodes(tenant, ownTargets, { poll: true });

  const driverName = (driver: string) =>
    sandboxDriverDisplayName(driver, driversQuery.data?.items, (key) =>
      i18n.exists(`machines:sandbox.drivers.${key}`)
        ? t(`machines:sandbox.drivers.${key}` as never)
        : undefined,
    );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.nodes")} />
      <NodesTable
        tenant={tenant}
        showTarget
        nodes={targets.data ? all.nodes : undefined}
        isPending={targets.isPending || all.isPending}
        error={targets.error ?? all.error}
        onRetry={() => {
          void targets.refetch();
          all.refetch();
        }}
        empty={{
          title: t("machines:emptyNodes.title"),
          description: t("machines:emptyNodes.allDescription"),
        }}
      />
      {sandboxTargets.length > 0 ? (
        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("machines:managedSandboxes.title")}</CardTitle>
            <CardDescription>{t("machines:managedSandboxes.description")}</CardDescription>
          </CardHeader>
          <CardContent>
            <ul className="divide-y text-xs">
              {sandboxTargets.map((target) => {
                const sb = target.sandbox;
                const caps = enabledSandboxCapabilities(sb?.capabilities);
                return (
                  <li
                    key={target.id}
                    className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                  >
                    <div className="flex min-w-0 flex-col gap-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <Link
                          to="/t/$tenantSlug/targets/$targetId"
                          params={{ tenantSlug: tenant, targetId: target.id }}
                          className="font-medium hover:underline"
                        >
                          {target.name}
                        </Link>
                        <StatusBadge kind="target" status={target.status} />
                        {sb ? <Badge variant="secondary">{driverName(sb.driver)}</Badge> : null}
                        {sb ? (
                          <Badge variant="outline">
                            {t(`machines:sandbox.hostings.${sb.hosting}`)}
                          </Badge>
                        ) : null}
                      </div>
                      {sb ? (
                        <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
                          <span className="tabular-nums">
                            {t("machines:sandbox.concurrency")}:{" "}
                            {t("machines:sandbox.concurrencyValue", {
                              running: sb.running_instances,
                              max: sb.max_concurrency,
                            })}
                          </span>
                          {caps.map((flag) => (
                            <Badge key={flag} variant="outline">
                              {t(`machines:sandbox.capabilities.${flag}`)}
                            </Badge>
                          ))}
                        </div>
                      ) : null}
                    </div>
                    {canViewInstances ? (
                      <Button
                        variant="outline"
                        size="sm"
                        nativeButton={false}
                        render={
                          <Link
                            to="/t/$tenantSlug/instances"
                            params={{ tenantSlug: tenant }}
                            search={{ target: target.id }}
                          />
                        }
                      >
                        {t("machines:actions.viewInstances")}
                      </Button>
                    ) : null}
                  </li>
                );
              })}
            </ul>
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
