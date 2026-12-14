import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { InfoIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { secretsQuery } from "~/features/config/api";
import { instanceSecretBindingsQuery } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Instance = components["schemas"]["Instance"];
type SecretScope = components["schemas"]["Secret"]["scope"];
type BindableSecretType = "env" | "file";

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
  const { t } = useTranslation("instances");
  const queryClient = useQueryClient();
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
  // 服务端 PUT /secret-bindings 会以 400 拒绝任何 usable=false 的密钥；保存变更时自动剔除已不可用的旧绑定，避免所有者被死锁。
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

  // 仍已绑定但不再属于项目可见列表（例如权限收紧导致 usable=false）的密钥继续展示，便于所有者解绑。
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

  return (
    <Card>
      <CardHeader className="border-b">
        <CardTitle>{t("secretBindings.title")}</CardTitle>
        <CardDescription>{t("secretBindings.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {instance.state === "running" ? (
          <Alert>
            <InfoIcon />
            <AlertDescription>{t("secretBindings.restartNotice")}</AlertDescription>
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
          <p className="text-xs text-muted-foreground">{t("secretBindings.empty")}</p>
        ) : (
          <ul className="divide-y" aria-label={t("secretBindings.title")}>
            {rows.map((item) => (
              <li
                key={item.id}
                className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
              >
                <div className="flex min-w-0 flex-col gap-1">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="font-medium text-sm">{item.name}</span>
                    <Badge variant="secondary" className="text-[10px]">
                      {t(`secretBindings.scopes.${item.scope}`)}
                    </Badge>
                    <Badge variant="outline" className="text-[10px]">
                      {t(`secretBindings.types.${item.type}`)}
                    </Badge>
                    {!item.usable ? (
                      <Badge
                        variant="outline"
                        className="bg-warning/15 text-warning-foreground text-[10px]"
                      >
                        {t("secretBindings.unusable")}
                      </Badge>
                    ) : null}
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground">
                    {item.type === "env" && item.envName ? (
                      <code className="font-mono">{item.envName}</code>
                    ) : null}
                    {item.type === "file" && item.fileName ? (
                      <code className="font-mono">/run/opengent/secrets/{item.fileName}</code>
                    ) : null}
                    {item.last4 ? (
                      <span className="font-mono tabular-nums">••••{item.last4}</span>
                    ) : null}
                    {item.description ? <span>{item.description}</span> : null}
                  </div>
                </div>
                <Switch
                  aria-label={t("secretBindings.toggle", { name: item.name })}
                  checked={item.bound}
                  disabled={update.isPending}
                  onCheckedChange={(checked) => toggle(item.id, checked)}
                />
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}
