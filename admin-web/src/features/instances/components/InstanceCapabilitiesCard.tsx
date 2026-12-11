import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RotateCcwIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { instanceCapabilitiesQuery, instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Instance = components["schemas"]["Instance"];
type InstanceCapability = components["schemas"]["InstanceCapability"];

type InstanceCapabilitiesCardProps = {
  tenant: string;
  instance: Instance;
  isOwner: boolean;
};

export function InstanceCapabilitiesCard({
  tenant,
  instance,
  isOwner,
}: InstanceCapabilitiesCardProps) {
  const { t } = useTranslation("instances");
  const queryClient = useQueryClient();
  const query = useQuery({
    ...instanceCapabilitiesQuery(tenant, instance.id),
    enabled: isOwner,
    retry: false,
  });

  const update = useApiMutation({
    mutationFn: (item: {
      capability_type: InstanceCapability["capability_type"];
      capability_id: string;
      enabled?: boolean;
    }) =>
      api.capabilities.setInstance({
        path: { instance: instance.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: { items: [item] },
      }),
    onSuccess: (next) => {
      queryClient.setQueryData(instanceCapabilitiesQuery(tenant, instance.id).queryKey, next);
      void queryClient.invalidateQueries({ queryKey: instanceKeys.detail(tenant, instance.id) });
    },
    success: t("capabilities.updated"),
  });

  if (!isOwner) return null;

  const items = query.data?.items ?? [];

  return (
    <Card>
      <CardHeader className="border-b">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <CardTitle>{t("capabilities.title")}</CardTitle>
            {query.data?.managed_only ? (
              <Badge variant="secondary">{t("capabilities.managedOnly")}</Badge>
            ) : null}
            {instance.capability_sync_revision !== undefined &&
            instance.capability_sync_revision > 0 ? (
              <Badge variant="outline" className="font-mono text-[11px] tabular-nums">
                {t("capabilities.syncRevision", { rev: instance.capability_sync_revision })}
              </Badge>
            ) : null}
          </div>
        </div>
        <CardDescription>
          {query.data?.managed_only
            ? t("capabilities.managedOnlyDescription")
            : t("capabilities.description")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <div className="flex flex-col gap-2">
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
          </div>
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : items.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t("capabilities.empty")}</p>
        ) : (
          <ul className="divide-y" aria-label={t("capabilities.title")}>
            {items.map((item) => (
              <li
                key={`${item.capability_type}:${item.capability_id}`}
                className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
              >
                <div className="flex min-w-0 flex-col gap-1">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant="outline" className="text-[10px]">
                      {t(`capabilities.types.${item.capability_type}`)}
                    </Badge>
                    <span className="font-medium text-sm">{item.name}</span>
                    <Badge variant="secondary" className="text-[10px]">
                      {t(`capabilities.sources.${item.source}`)}
                    </Badge>
                    <Badge variant="outline" className="text-[10px]">
                      {t(`capabilities.modes.${item.mode}`)}
                    </Badge>
                    <span className="font-mono text-[11px] text-muted-foreground tabular-nums">
                      {t("capabilities.version", { version: item.version })}
                    </span>
                  </div>
                </div>
                <div className="flex items-center gap-2">
                  {item.member_set ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      disabled={update.isPending}
                      onClick={() =>
                        update.mutate({
                          capability_type: item.capability_type,
                          capability_id: item.capability_id,
                        })
                      }
                    >
                      <RotateCcwIcon data-icon="inline-start" />
                      {t("capabilities.resetDefault")}
                    </Button>
                  ) : null}
                  <Switch
                    aria-label={t("capabilities.toggle", { name: item.name })}
                    checked={item.enabled}
                    disabled={update.isPending}
                    onCheckedChange={(checked) =>
                      update.mutate({
                        capability_type: item.capability_type,
                        capability_id: item.capability_id,
                        enabled: checked,
                      })
                    }
                  />
                </div>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}
