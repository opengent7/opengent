import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { ClockIcon, KeyRoundIcon, LogInIcon, PlusIcon, RefreshCwIcon } from "~/components/icons";
import { maskSecretLast4 } from "~/lib/format";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  type GatewayAccount,
  gatewayAccountsQuery,
  type GatewayProvider,
  globalRouteHealthQuery,
  isSubscriptionUpstreamProvider,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { AccountDialog } from "~/features/model-gateway/components/AccountDialog";
import { SubscriptionQuotaSummary } from "~/features/model-gateway/components/SubscriptionQuotaSummary";
import { SubscriptionSignInDialog } from "~/features/model-gateway/components/SubscriptionSignInDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type AccountsTableProps = { tenant: string; provider: GatewayProvider };

async function runRefreshAccountUsage(
  tenant: string,
  accountId: string,
  setRefreshingAccountId: (id: string | null) => void,
) {
  setRefreshingAccountId(accountId);
  try {
    return await api.modelGateway.refreshAccountUsage({
      path: { account: accountId },
      headers: { "X-OpenGent-Tenant": tenant, "Idempotency-Key": crypto.randomUUID() },
    });
  } finally {
    setRefreshingAccountId(null);
  }
}

export function AccountsTable({ tenant, provider }: AccountsTableProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const native = provider.provider_kind === "native";
  const isSubscription = isSubscriptionUpstreamProvider(provider.upstream_provider);
  const [cursor, setCursor] = useState<string | undefined>();
  const [signInOpen, setSignInOpen] = useState<{ label?: string } | null>(null);
  const [refreshingAccountId, setRefreshingAccountId] = useState<string | null>(null);
  const query = useQuery(gatewayAccountsQuery(tenant, provider.id, cursor));
  const healthQuery = useQuery({
    ...globalRouteHealthQuery(tenant),
    enabled: native,
  });
  const cooldownByAccount = new Map<string, { routeGroupId: string; remainingSec: number }>();
  for (const g of healthQuery.data?.items ?? []) {
    for (const m of g.health.members ?? []) {
      if (m.provider_id !== provider.id) continue;
      for (const acc of m.accounts ?? []) {
        const remaining = acc.cooldown?.remaining_seconds ?? 0;
        if (remaining > 0) {
          const prev = cooldownByAccount.get(acc.account_id);
          if (!prev || remaining > prev.remainingSec) {
            cooldownByAccount.set(acc.account_id, {
              routeGroupId: g.route_group_id,
              remainingSec: remaining,
            });
          }
        }
      }
    }
  }
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "gateway_accounts", tenant, providerId: provider.id },
  );
  const [dialog, setDialog] = useState<
    { mode: "create" } | { mode: "edit" | "rotate"; account: GatewayAccount } | null
  >(null);
  const [deleting, setDeleting] = useState<GatewayAccount | null>(null);
  const toggleStatus = useApiMutation({
    mutationFn: ({ account, active }: { account: GatewayAccount; active: boolean }) =>
      api.modelGateway.updateAccount({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id, account: account.id },
        body: { status: active ? "active" : "disabled" },
      }),
    invalidate: [
      modelGatewayKeys.accounts(tenant, provider.id),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: t("modelGateway:accounts.updated"),
  });
  const remove = useApiMutation({
    mutationFn: (a: GatewayAccount) =>
      api.modelGateway.deleteAccount({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id, account: a.id },
      }),
    invalidate: [
      modelGatewayKeys.accounts(tenant, provider.id),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: t("modelGateway:accounts.deleted"),
  });
  const refreshUsage = useApiMutation({
    mutationFn: (a: GatewayAccount) => runRefreshAccountUsage(tenant, a.id, setRefreshingAccountId),
    invalidate: [
      modelGatewayKeys.accounts(tenant, provider.id),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: t("modelGateway:accounts.usageRefreshed"),
  });
  const columns: ColumnDef<GatewayAccount>[] = [
    {
      id: "label",
      header: t("modelGateway:accounts.fields.label"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.account_label}</span>
          {row.original.external_account_ref ? (
            <span className="font-mono text-muted-foreground">
              {row.original.external_account_ref}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "authKind",
      header: t("modelGateway:accounts.fields.authKind"),
      cell: ({ row }) => t(`modelGateway:authKinds.${row.original.auth_kind}`),
    },
    {
      id: "credential",
      header: t("modelGateway:accounts.fields.credential"),
      cell: ({ row }) =>
        row.original.credential_last4 ? (
          <span className="font-mono text-muted-foreground">
            {maskSecretLast4(row.original.credential_last4)}
          </span>
        ) : (
          <span className="text-muted-foreground">—</span>
        ),
    },
    ...(isSubscription
      ? [
          {
            id: "quota",
            header: t("modelGateway:accounts.fields.quota"),
            meta: { label: t("modelGateway:accounts.fields.quota"), className: "min-w-44" },
            cell: ({ row }) => <SubscriptionQuotaSummary account={row.original} />,
          } satisfies ColumnDef<GatewayAccount>,
        ]
      : []),
    {
      id: "limits",
      header: t("modelGateway:accounts.fields.limits"),
      meta: { label: t("modelGateway:accounts.fields.limits") },
      cell: ({ row }) => {
        const { max_concurrency: conc, max_rpm: rpm } = row.original.limits;
        if (conc === undefined && rpm === undefined) {
          return (
            <span className="text-muted-foreground">{t("modelGateway:accounts.limitDefault")}</span>
          );
        }
        const show = (v: number | undefined) =>
          v === undefined
            ? t("modelGateway:accounts.limitDefault")
            : v === 0
              ? t("modelGateway:accounts.limitUnlimited")
              : String(v);
        return (
          <span className="tabular-nums">
            {t("modelGateway:accounts.limitsSummary", { concurrency: show(conc), rpm: show(rpm) })}
          </span>
        );
      },
    },
    {
      id: "status",
      header: t("modelGateway:accounts.fields.status"),
      cell: ({ row }) => {
        const acc = row.original;
        const cooling = cooldownByAccount.get(acc.id);
        return (
          <div className="flex flex-wrap items-center gap-2">
            {native ? (
              <Switch
                aria-label={t("modelGateway:accounts.toggleStatus", { name: acc.account_label })}
                checked={acc.status !== "disabled"}
                disabled={toggleStatus.isPending}
                onCheckedChange={(active) => toggleStatus.mutate({ account: acc, active })}
              />
            ) : null}
            <StatusBadge kind="gatewayAccount" status={acc.status} />
            {cooling ? (
              <Link
                to="/t/$tenantSlug/config/route-groups/$routeGroupId"
                params={{ tenantSlug: tenant, routeGroupId: cooling.routeGroupId }}
                search={{ tab: "health" }}
              >
                <Badge variant="outline" className="gap-1 text-xs tabular-nums">
                  <ClockIcon className="size-3" />
                  {t("modelGateway:accounts.coolingBadge", { sec: cooling.remainingSec })}
                </Badge>
              </Link>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "updated",
      header: t("modelGateway:accounts.fields.updatedAt"),
      meta: { label: t("modelGateway:accounts.fields.updatedAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDateTime(row.original.updated_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-56 text-right" },
      cell: ({ row }) =>
        native ? (
          <div className="flex justify-end gap-1">
            {isSubscription ? (
              <>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={refreshUsage.isPending && refreshingAccountId === row.original.id}
                  onClick={() => refreshUsage.mutate(row.original)}
                >
                  {refreshUsage.isPending && refreshingAccountId === row.original.id ? (
                    <Spinner data-icon="inline-start" />
                  ) : (
                    <RefreshCwIcon className="size-3.5" data-icon="inline-start" />
                  )}
                  {t("modelGateway:accounts.refreshUsage")}
                </Button>
                {row.original.status === "error" || row.original.last_error_code ? (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => setSignInOpen({ label: row.original.account_label })}
                  >
                    {t("modelGateway:accounts.reLogin")}
                  </Button>
                ) : null}
              </>
            ) : row.original.auth_kind === "api_key" ||
              row.original.auth_kind === "service_token" ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() => setDialog({ mode: "rotate", account: row.original })}
              >
                {t("modelGateway:accounts.rotate")}
              </Button>
            ) : null}
            <Button
              variant="ghost"
              size="sm"
              onClick={() => setDialog({ mode: "edit", account: row.original })}
            >
              {t("common:actions.edit")}
            </Button>
            <Button variant="ghost" size="sm" onClick={() => setDeleting(row.original)}>
              {t("common:actions.delete")}
            </Button>
          </div>
        ) : null,
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(a) => a.id}
        pagination={pagination}
        toolbar={
          native ? (
            isSubscription ? (
              <Button size="sm" onClick={() => setSignInOpen({})}>
                <LogInIcon data-icon="inline-start" />
                {t("modelGateway:accounts.deviceSignIn")}
              </Button>
            ) : (
              <Button size="sm" onClick={() => setDialog({ mode: "create" })}>
                <PlusIcon data-icon="inline-start" />
                {t("modelGateway:accounts.create")}
              </Button>
            )
          ) : (
            <p className="text-sm text-muted-foreground">
              {t("modelGateway:accounts.externalNote")}
            </p>
          )
        }
        empty={{
          icon: KeyRoundIcon,
          title: t("modelGateway:accounts.empty"),
          description: native
            ? isSubscription
              ? t("modelGateway:accounts.subscriptionEmptyDescription")
              : t("modelGateway:accounts.emptyDescription")
            : t("modelGateway:accounts.externalNote"),
        }}
      />
      {dialog ? (
        <AccountDialog
          tenant={tenant}
          providerId={provider.id}
          mode={dialog.mode}
          account={dialog.mode === "create" ? null : dialog.account}
          onClose={() => setDialog(null)}
        />
      ) : null}
      {isSubscription ? (
        <SubscriptionSignInDialog
          tenant={tenant}
          provider={provider}
          open={signInOpen !== null}
          onOpenChange={(o) => !o && setSignInOpen(null)}
          initialLabel={signInOpen?.label ?? ""}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("modelGateway:accounts.deleteTitle")}
        description={
          isSubscription
            ? t("modelGateway:accounts.deleteSubscriptionDescription", {
                name: deleting?.account_label ?? "",
              })
            : t("modelGateway:accounts.deleteDescription", {
                name: deleting?.account_label ?? "",
              })
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (deleting) await remove.mutateAsync(deleting);
        }}
      />
    </>
  );
}
