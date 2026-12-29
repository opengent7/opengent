import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { InfoIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchInput } from "~/components/SearchInput";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { secretsQuery } from "~/features/config/api";
import { instanceSecretBindingsQuery } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatNumber, maskSecretLast4 } from "~/lib/format";

type Instance = components["schemas"]["Instance"];
type SecretScope = components["schemas"]["Secret"]["scope"];
type BindableSecretType = "env" | "file";

const INITIAL_VISIBLE_COUNT = 50;
const VISIBLE_STEP = 50;
const SEARCH_THRESHOLD = 20;

type SecretRow = {
  id: string;
  name: string;
  scope: SecretScope;
  type: BindableSecretType;
  envName?: string;
  fileName?: string;
  last4?: string;
  description?: string;
  bound: boolean;
  usable: boolean;
};

type InstanceSecretBindingsCardProps = {
  tenant: string;
  instance: Instance;
  isOwner: boolean;
};

export function InstanceSecretBindingsCard({
  tenant,
  instance,
  isOwner,
}: InstanceSecretBindingsCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const queryClient = useQueryClient();
  const [listState, setListState] = useState<{
    instanceId: string;
    searchText: string;
    visibleCount: number;
  }>(() => ({
    instanceId: instance.id,
    searchText: "",
    visibleCount: INITIAL_VISIBLE_COUNT,
  }));
  const searchText = listState.instanceId === instance.id ? listState.searchText : "";
  const visibleCount =
    listState.instanceId === instance.id ? listState.visibleCount : INITIAL_VISIBLE_COUNT;
  const deferredSearch = useDeferredValue(searchText);
  const bindingsQueryKey = instanceSecretBindingsQuery(tenant, instance.id).queryKey;

  const secrets = useQuery({
    ...secretsQuery(tenant, { project_id: instance.project_id }),
    enabled: isOwner,
    retry: false,
  });
  const bindings = useQuery({
    ...instanceSecretBindingsQuery(tenant, instance.id),
    enabled: isOwner,
    retry: false,
  });

  const update = useApiMutation({
    mutationFn: (secretIds: string[]) =>
      api.secrets.setInstanceBindings({
        path: { instance: instance.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: { secret_ids: secretIds },
      }),
    onSuccess: (next) => {
      queryClient.setQueryData(bindingsQueryKey, next);
      void queryClient.invalidateQueries({ queryKey: bindingsQueryKey });
    },
    success: t("secretBindings.updated"),
    toastError: false,
  });

  if (!isOwner) return null;

  const bindingItems = bindings.data?.items ?? [];
  const bindingsById = new Map(bindingItems.map((b) => [b.secret_id, b]));
  const usableBoundIds = new Set(bindingItems.filter((b) => b.usable).map((b) => b.secret_id));

  const rows: SecretRow[] = [];
  const seen = new Set<string>();

  for (const s of secrets.data?.items ?? []) {
    if (s.type === "api_key") continue;
    seen.add(s.id);
    const binding = bindingsById.get(s.id);
    rows.push({
      id: s.id,
      name: s.name,
      scope: s.scope,
      type: s.type,
      envName: s.env_name || undefined,
      fileName: s.file_name || undefined,
      last4: s.last4 || undefined,
      description: s.description || undefined,
      bound: Boolean(binding),
      usable: binding ? binding.usable : true,
    });
  }

  for (const b of bindingItems) {
    if (seen.has(b.secret_id) || b.type === "api_key") continue;
    rows.push({
      id: b.secret_id,
      name: b.name,
      scope: b.scope,
      type: b.type,
      bound: true,
      usable: b.usable,
    });
  }

  const toggle = (secretId: string, checked: boolean) => {
    const next = new Set(usableBoundIds);
    if (checked) next.add(secretId);
    else next.delete(secretId);
    update.mutate([...next]);
  };

  const isPending = secrets.isPending || bindings.isPending;
  const loadError = bindings.error ?? secrets.error;
  const showSearch = rows.length > SEARCH_THRESHOLD;
  const needle = showSearch ? deferredSearch.trim().toLowerCase() : "";
  const filteredRows = needle
    ? rows.filter((item) => {
        const hay = [
          item.name,
          item.envName,
          item.fileName,
          item.description,
          t(`instances:secretBindings.scopes.${item.scope}`),
          t(`instances:secretBindings.types.${item.type}`),
        ]
          .filter(Boolean)
          .join(" ")
          .toLowerCase();
        return hay.includes(needle);
      })
    : rows;
  const visibleRows = filteredRows.slice(0, visibleCount);
  const hasMore = filteredRows.length > visibleRows.length;

  const handleSearchChange = (next: string) =>
    setListState({
      instanceId: instance.id,
      searchText: next,
      visibleCount: INITIAL_VISIBLE_COUNT,
    });

  return (
    <Card>
      <CardHeader className="border-b">
        <CardTitle>{t("instances:secretBindings.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {instance.state === "running" ? (
          <Alert>
            <InfoIcon />
            <AlertDescription>{t("instances:secretBindings.restartNotice")}</AlertDescription>
          </Alert>
        ) : null}
        {update.error ? <ErrorAlert error={update.error} /> : null}
        {isPending ? (
          <div className="flex flex-col gap-2">
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
          </div>
        ) : loadError ? (
          <ErrorAlert
            error={loadError}
            onRetry={() => {
              void secrets.refetch();
              void bindings.refetch();
            }}
          />
        ) : rows.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t("instances:secretBindings.empty")}</p>
        ) : (
          <>
            {showSearch ? (
              <SearchInput
                value={searchText}
                onChange={handleSearchChange}
                placeholder={t("instances:secretBindings.searchPlaceholder")}
                className="w-full sm:w-64"
              />
            ) : null}
            {filteredRows.length === 0 ? (
              <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                <span>{t("common:table.noMatch")}</span>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={() => handleSearchChange("")}
                >
                  {t("common:actions.clear")}
                </Button>
              </div>
            ) : (
              <>
                <ul className="divide-y" aria-label={t("instances:secretBindings.title")}>
                  {visibleRows.map((item) => (
                    <li
                      key={item.id}
                      className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                    >
                      <div className="flex min-w-0 flex-col gap-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-sm font-medium">{item.name}</span>
                          <Badge variant="secondary" className="text-xs">
                            {t(`instances:secretBindings.scopes.${item.scope}`)}
                          </Badge>
                          <Badge variant="outline" className="text-xs">
                            {t(`instances:secretBindings.types.${item.type}`)}
                          </Badge>
                          {!item.usable ? (
                            <Badge
                              variant="outline"
                              className="bg-warning/15 text-xs text-warning-foreground"
                            >
                              {t("instances:secretBindings.unusable")}
                            </Badge>
                          ) : null}
                        </div>
                        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                          {item.type === "env" && item.envName ? (
                            <code className="font-mono">{item.envName}</code>
                          ) : null}
                          {item.type === "file" && item.fileName ? (
                            <code className="font-mono">/run/opengent/secrets/{item.fileName}</code>
                          ) : null}
                          {item.last4 ? (
                            <span className="font-mono tabular-nums">
                              {maskSecretLast4(item.last4)}
                            </span>
                          ) : null}
                          {item.description ? <span>{item.description}</span> : null}
                        </div>
                      </div>
                      <Switch
                        aria-label={t("instances:secretBindings.toggle", { name: item.name })}
                        checked={item.bound}
                        disabled={update.isPending}
                        onCheckedChange={(checked) => toggle(item.id, checked)}
                      />
                    </li>
                  ))}
                </ul>
                {hasMore ? (
                  <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs text-muted-foreground">
                    <span className="tabular-nums">
                      {t("common:table.showingOf", {
                        shown: formatNumber(visibleRows.length),
                        total: formatNumber(filteredRows.length),
                      })}
                    </span>
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      onClick={() =>
                        setListState({
                          instanceId: instance.id,
                          searchText,
                          visibleCount: visibleCount + VISIBLE_STEP,
                        })
                      }
                    >
                      {t("common:actions.showMore")}
                    </Button>
                  </div>
                ) : null}
              </>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}
