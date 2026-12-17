import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ArrowUpCircleIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { instanceAgentVersionsQuery, instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Instance = components["schemas"]["Instance"];
type AgentOption = components["schemas"]["InstanceAgentVersionOptions"];

type InstanceAgentVersionsCardProps = {
  tenant: string;
  instance: Instance;
  canManage: boolean;
};

export function InstanceAgentVersionsCard({
  tenant,
  instance,
  canManage,
}: InstanceAgentVersionsCardProps) {
  const { t } = useTranslation(["instances"]);
  const query = useQuery({
    ...instanceAgentVersionsQuery(tenant, instance.id),
    enabled: instance.state !== "purged",
  });

  const upgrade = useApiMutation({
    mutationFn: (v: { agentKeys?: string[]; label?: string }) =>
      api.instances.upgradeAgentVersions({
        path: { instance: instance.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: v.agentKeys ? { agent_keys: v.agentKeys } : {},
      }),
    invalidate: [instanceKeys.detail(tenant, instance.id)],
    success: (_, v) =>
      v.label
        ? t("instances:agentVersions.upgradedOne", { name: v.label })
        : t("instances:agentVersions.upgraded"),
    toastError: false,
  });

  if (instance.state === "purged") return null;

  const canUpgradeState =
    instance.state !== "deleting" &&
    instance.state !== "reclaiming" &&
    instance.state !== "archived";
  const allowUpgrade = canManage && canUpgradeState;
  const agents: AgentOption[] = query.data?.agents ?? [];
  const upgradableCount = agents.filter((a) => a.upgrade_available).length;
  const resolvedMap = instance.resolved_agent_versions ?? {};

  // 仅当存在已保留版本、可升级版本或模式生效时展示，避免镜像模式下对无数据实例增加噪音。
  if (
    !query.isPending &&
    !query.isError &&
    agents.length === 0 &&
    Object.keys(resolvedMap).length === 0
  ) {
    return null;
  }

  return (
    <Card data-testid="instance-agent-versions-card">
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <CardTitle>{t("instances:agentVersions.title")}</CardTitle>
          <CardDescription>{t("instances:agentVersions.description")}</CardDescription>
        </div>
        {allowUpgrade && upgradableCount > 0 ? (
          <Button
            size="sm"
            variant="outline"
            disabled={upgrade.isPending}
            onClick={() => upgrade.mutate({})}
          >
            {upgrade.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <ArrowUpCircleIcon data-icon="inline-start" />
            )}
            {t("instances:agentVersions.upgradeAll")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {upgrade.error ? <ErrorAlert error={upgrade.error} /> : null}
        {query.isPending ? (
          <Skeleton className="h-20" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : agents.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t("instances:agentVersions.empty")}</p>
        ) : (
          <div className="flex flex-col divide-y rounded-md border">
            {agents.map((a) => {
              const retained = a.resolved_version || resolvedMap[a.agent_key];
              const latest = a.latest_version || a.default_version;
              return (
                <div
                  key={a.agent_key}
                  className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 text-xs"
                >
                  <div className="flex flex-col gap-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">{a.display_name}</span>
                      <span className="font-mono text-muted-foreground">{a.agent_key}</span>
                      {a.upgrade_available ? (
                        <Badge variant="default">
                          {t("instances:agentVersions.upgradeAvailable")}
                        </Badge>
                      ) : retained ? (
                        <Badge variant="secondary">{t("instances:agentVersions.upToDate")}</Badge>
                      ) : null}
                    </div>
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-0.5 text-muted-foreground">
                      <span>
                        {t("instances:agentVersions.resolved")}:{" "}
                        <span className="font-mono text-foreground">
                          {retained || t("instances:agentVersions.notStarted")}
                        </span>
                      </span>
                      {latest ? (
                        <span>
                          {t("instances:agentVersions.latest")}:{" "}
                          <span className="font-mono text-foreground">{latest}</span>
                        </span>
                      ) : null}
                    </div>
                  </div>
                  {allowUpgrade && a.upgrade_available ? (
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={upgrade.isPending}
                      onClick={() =>
                        upgrade.mutate({ agentKeys: [a.agent_key], label: a.display_name })
                      }
                    >
                      <ArrowUpCircleIcon data-icon="inline-start" />
                      {t("instances:agentVersions.upgradeOne")}
                    </Button>
                  ) : null}
                </div>
              );
            })}
          </div>
        )}
      </CardContent>
    </Card>
  );
}
