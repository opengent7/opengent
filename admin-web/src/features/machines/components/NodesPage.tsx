import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { useCan } from "~/features/access/useCan";
import {
  normalizeTarget,
  sandboxDriversQuery,
  targetsQuery,
  useAllNodes,
} from "~/features/machines/api";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { isReadOnlyPool } from "~/features/machines/pool";
import { enabledSandboxCapabilities } from "~/features/machines/sandboxCapabilities";
import { useRowWindow } from "~/hooks/useRowWindow";

const SANDBOX_ROW_HEIGHT = 68;
const SANDBOX_VIEWPORT_HEIGHT = 480;
const SANDBOX_VIRTUAL_THRESHOLD = 40;

function selectNormalizedTargets<T extends { items: components["schemas"]["Target"][] }>(data: T) {
  return { ...data, items: data.items.map(normalizeTarget) };
}

type NodesPageProps = { tenant: string };

export function NodesPage({ tenant }: NodesPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.nodes")} />
      <NodesTableSection tenant={tenant} />
      <ManagedSandboxesCard tenant={tenant} />
    </div>
  );
}

function NodesTableSection({ tenant }: { tenant: string }) {
  const { t } = useTranslation("machines");
  const targets = useQuery({ ...targetsQuery(tenant), select: selectNormalizedTargets });
  const ownTargets = targets.data?.items.filter((x) => !isReadOnlyPool(x, tenant));
  const all = useAllNodes(tenant, ownTargets, { poll: true });

  return (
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
        title: t("emptyNodes.title"),
        description: t("emptyNodes.allDescription"),
      }}
    />
  );
}

function ManagedSandboxesCard({ tenant }: { tenant: string }) {
  const { t, i18n } = useTranslation("machines");
  const canViewInstances = useCan("instances.view");
  const targets = useQuery({ ...targetsQuery(tenant), select: selectNormalizedTargets });
  const sandboxTargets = (targets.data?.items ?? []).filter(
    (x) => !isReadOnlyPool(x, tenant) && x.type === "sandbox",
  );
  const driversQuery = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: sandboxTargets.length > 0,
    retry: false,
  });
  const {
    range,
    ref: scrollerRef,
    enabled: isVirtualized,
  } = useRowWindow<HTMLDivElement>(
    sandboxTargets.length,
    SANDBOX_ROW_HEIGHT,
    SANDBOX_VIEWPORT_HEIGHT,
    SANDBOX_VIRTUAL_THRESHOLD,
  );

  if (sandboxTargets.length === 0) return null;

  const driverNameByKey = new Map<string, string>();
  for (const d of driversQuery.data?.items ?? []) {
    const trimmed = d.display_name?.trim();
    if (trimmed) driverNameByKey.set(d.driver, trimmed);
  }
  const driverName = (driver: string) => {
    const mapped = driverNameByKey.get(driver);
    if (mapped) return mapped;
    return i18n.exists(`machines:sandbox.drivers.${driver}`)
      ? t(`sandbox.drivers.${driver}` as never)
      : driver;
  };
  const visibleTargets = isVirtualized
    ? sandboxTargets.slice(range.startIndex, range.endIndex)
    : sandboxTargets;

  return (
    <Card>
      <CardHeader className="border-b">
        <CardTitle>{t("managedSandboxes.title")}</CardTitle>
        <CardDescription>{t("managedSandboxes.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <div
          ref={scrollerRef}
          className={isVirtualized ? "max-h-[30rem] overflow-y-auto" : undefined}
        >
          <ul className="divide-y text-xs">
            {isVirtualized && range.topSpacer > 0 ? (
              <li aria-hidden="true" className="border-0 p-0" style={{ height: range.topSpacer }} />
            ) : null}
            {visibleTargets.map((target) => {
              const sb = target.sandbox;
              const caps = enabledSandboxCapabilities(sb?.capabilities);
              return (
                <li
                  key={target.id}
                  className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                  style={isVirtualized ? { minHeight: SANDBOX_ROW_HEIGHT } : undefined}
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
                        <Badge variant="outline">{t(`sandbox.hostings.${sb.hosting}`)}</Badge>
                      ) : null}
                    </div>
                    {sb ? (
                      <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
                        <span className="tabular-nums">
                          {t("sandbox.concurrency")}:{" "}
                          {t("sandbox.concurrencyValue", {
                            running: sb.running_instances,
                            max: sb.max_concurrency,
                          })}
                        </span>
                        {caps.map((flag) => (
                          <Badge key={flag} variant="outline">
                            {t(`sandbox.capabilities.${flag}`)}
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
                      {t("actions.viewInstances")}
                    </Button>
                  ) : null}
                </li>
              );
            })}
            {isVirtualized && range.bottomSpacer > 0 ? (
              <li
                aria-hidden="true"
                className="border-0 p-0"
                style={{ height: range.bottomSpacer }}
              />
            ) : null}
          </ul>
        </div>
      </CardContent>
    </Card>
  );
}
