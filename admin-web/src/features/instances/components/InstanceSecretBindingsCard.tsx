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
type Secret = components["schemas"]["Secret"];
type InstanceSecretBinding = components["schemas"]["InstanceSecretBinding"];
type SecretScope = Secret["scope"];
type BindableSecretType = "env" | "file";

const INITIAL_VISIBLE_COUNT = 50;
const VISIBLE_STEP = 50;
const SEARCH_THRESHOLD = 20;
const EMPTY_SECRETS: readonly Secret[] = [];
const EMPTY_BINDINGS: readonly InstanceSecretBinding[] = [];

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

type DerivedSecretBindings = {
  rows: readonly SecretRow[];
  usableBoundIds: ReadonlySet<string>;
};

const derivedSecretsCache = new WeakMap<
  readonly Secret[],
  WeakMap<readonly InstanceSecretBinding[], DerivedSecretBindings>
>();

function deriveSecretBindings(
  secretItems: readonly Secret[],
  bindingItems: readonly InstanceSecretBinding[],
): DerivedSecretBindings {
  let byBindings = derivedSecretsCache.get(secretItems);
  if (byBindings) {
    const hit = byBindings.get(bindingItems);
    if (hit) return hit;
  } else {
    byBindings = new WeakMap();
    derivedSecretsCache.set(secretItems, byBindings);
  }
  const bindingsById = new Map<string, InstanceSecretBinding>();
  const usableBoundIds = new Set<string>();
  for (const b of bindingItems) {
    bindingsById.set(b.secret_id, b);
    if (b.usable) usableBoundIds.add(b.secret_id);
  }
  const rows: SecretRow[] = [];
  const seen = new Set<string>();
  for (const s of secretItems) {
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
  const derived: DerivedSecretBindings = { rows, usableBoundIds };
  byBindings.set(bindingItems, derived);
  return derived;
}

type IndexedSecretRow = { item: SecretRow; haystack: string };
type SecretIndexEntry = { lang: string; entries: IndexedSecretRow[] };

const secretRowIndexCache = new WeakMap<readonly SecretRow[], SecretIndexEntry>();

function getIndexedSecretRows(
  rows: readonly SecretRow[],
  lang: string,
  t: (key: never) => string,
): IndexedSecretRow[] {
  const cached = secretRowIndexCache.get(rows);
  if (cached && cached.lang === lang) return cached.entries;
  const scopeLabels = new Map<string, string>();
  const typeLabels = new Map<string, string>();
  const entries: IndexedSecretRow[] = new Array(rows.length);
  for (let i = 0; i < rows.length; i++) {
    const item = rows[i]!;
    let scopeLabel = scopeLabels.get(item.scope);
    if (scopeLabel === undefined) {
      scopeLabel = t(`instances:secretBindings.scopes.${item.scope}` as never).toLowerCase();
      scopeLabels.set(item.scope, scopeLabel);
    }
    let typeLabel = typeLabels.get(item.type);
    if (typeLabel === undefined) {
      typeLabel = t(`instances:secretBindings.types.${item.type}` as never).toLowerCase();
      typeLabels.set(item.type, typeLabel);
    }
    const base = [item.name, item.envName, item.fileName, item.description]
      .filter(Boolean)
      .join(" ")
      .toLowerCase();
    entries[i] = {
      item,
      haystack: `${base} ${scopeLabel} ${typeLabel}`,
    };
  }
  secretRowIndexCache.set(rows, { lang, entries });
  return entries;
}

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
  const { t, i18n } = useTranslation(["instances", "common"]);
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

  const secretItems = secrets.data?.items ?? EMPTY_SECRETS;
  const bindingItems = bindings.data?.items ?? EMPTY_BINDINGS;
  const { rows, usableBoundIds } = deriveSecretBindings(secretItems, bindingItems);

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
  const lang = i18n.resolvedLanguage ?? i18n.language;
  let filteredRows: readonly SecretRow[];
  if (!needle) {
    filteredRows = rows;
  } else {
    const indexed = getIndexedSecretRows(rows, lang, t);
    const matched: SecretRow[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(needle)) matched.push(entry.item);
    }
    filteredRows = matched;
  }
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
