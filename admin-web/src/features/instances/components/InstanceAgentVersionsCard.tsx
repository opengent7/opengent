import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RocketIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { getSessionEpoch } from "~/features/auth/session";
import { instanceAgentVersionsQuery, instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Instance = components["schemas"]["Instance"];
type AgentOption = components["schemas"]["InstanceAgentVersionOptions"];

function isStrictlyNewerTimestamp(a: string | undefined, b: string | undefined): boolean {
  if (!a || !b || a === b) return false;
  const aMs = Date.parse(a);
  const bMs = Date.parse(b);
  if (Number.isFinite(aMs) && Number.isFinite(bMs)) {
    return aMs > bMs;
  }
  return a > b;
}

export function mergeUpdatedInstance(prev: Instance | undefined, updated: Instance): Instance {
  if (!prev) return updated;
  if (typeof prev.revision === "number" && typeof updated.revision === "number") {
    if (prev.revision > updated.revision) return prev;
    if (prev.revision < updated.revision) return updated;
    return isStrictlyNewerTimestamp(prev.updated_at, updated.updated_at) ? prev : updated;
  }
  return isStrictlyNewerTimestamp(prev.updated_at, updated.updated_at) ? prev : updated;
}

type InstanceAgentVersionsCardProps = {
  tenant: string;
  instance: Instance;
  canManage: boolean;
  isOwner: boolean;
};

export function InstanceAgentVersionsCard({
  tenant,
  instance,
  canManage,
  isOwner,
}: InstanceAgentVersionsCardProps) {
  const { t } = useTranslation(["instances"]);
  const queryClient = useQueryClient();
  const query = useQuery({
    ...instanceAgentVersionsQuery(tenant, instance.id),
    enabled: instance.state !== "purged",
  });

  const upgrade = useApiMutation({
    mutationFn: async (v: { agentKeys?: string[]; label?: string }) => {
      const epoch = getSessionEpoch();
      const updated = await api.instances.upgradeAgentVersions({
        path: { instance: instance.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: v.agentKeys ? { agent_keys: v.agentKeys } : {},
      });
      if (getSessionEpoch() === epoch) {
        const detailKey = instanceKeys.detail(tenant, instance.id);
        const hadInFlightDetail = queryClient.isFetching({ queryKey: detailKey, exact: true }) > 0;
        if (hadInFlightDetail) {
          await queryClient.cancelQueries({ queryKey: detailKey, exact: true });
        }
        if (getSessionEpoch() === epoch) {
          queryClient.setQueryData<Instance>(detailKey, (prev) =>
            mergeUpdatedInstance(prev, updated),
          );
          if (hadInFlightDetail) {
            void queryClient.invalidateQueries({ queryKey: detailKey, exact: true });
          }
        }
      }
      return updated;
    },
    invalidateFilters: () => [
      { queryKey: instanceAgentVersionsQuery(tenant, instance.id).queryKey, exact: true },
    ],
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
              <RocketIcon data-icon="inline-start" />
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
              const invalid = a.selected_version_invalid_reason;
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
                      ) : retained && retained === latest && !invalid && query.data.applies ? (
                        <Badge variant="secondary">{t("instances:agentVersions.upToDate")}</Badge>
                      ) : null}
                    </div>
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-0.5 text-muted-foreground">
                      {a.selected_version ? (
                        <span>
                          {t("instances:agentVersions.selected")}:{" "}
                          <span className="font-mono text-foreground">{a.selected_version}</span>
                        </span>
                      ) : null}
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
                      {isOwner && query.data.member_version_choice ? (
                        <>
                          <span>
                            {t("instances:agentVersions.delivered")}:{" "}
                            <span className="font-mono text-foreground">
                              {a.delivered_version || t("instances:t3.unknown")}
                            </span>
                          </span>
                          <span>
                            {t("instances:agentVersions.installed")}:{" "}
                            <span className="font-mono text-foreground">
                              {a.installed_version || t("instances:t3.unknown")}
                            </span>
                          </span>
                        </>
                      ) : null}
                    </div>
                    {invalid ? (
                      <p className="text-destructive">
                        {t(
                          `instances:agentVersions.invalid.${invalid === "artifact" || invalid === "policy" ? invalid : "unavailable"}`,
                        )}
                      </p>
                    ) : null}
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
                      <RocketIcon data-icon="inline-start" />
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
