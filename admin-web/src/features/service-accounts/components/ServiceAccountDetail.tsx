import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import {
  serviceAccountKeys,
  serviceAccountKeysQuery,
  serviceAccountQuery,
} from "~/features/service-accounts/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

const loadCredentialDialog = () =>
  import("~/features/api-tokens/components/CredentialDialog").then((m) => ({
    default: m.CredentialDialog,
  }));

type Token = components["schemas"]["ApiToken"];
type ServiceAccountDetailProps = { tenant: string; id: string; onClose: () => void };

export function ServiceAccountDetail({ tenant, id, onClose }: ServiceAccountDetailProps) {
  const { t } = useTranslation(["serviceAccounts", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const account = useQuery(serviceAccountQuery(tenant, id));
  const keys = useQuery(serviceAccountKeysQuery(tenant, id));
  const [generating, setGenerating] = useState<Token | "new" | null>(null);
  const [revoking, setRevoking] = useState<Token | null>(null);
  const revoke = useApiMutation({
    mutationFn: (key: string) =>
      api.serviceAccounts.revokeKey({
        path: { service_account: id, key },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [serviceAccountKeys.detail(tenant, id), serviceAccountKeys.list(tenant)],
    success: t("serviceAccounts:keys.revoked"),
  });
  const columns: ColumnDef<Token>[] = [
    { id: "name", header: t("serviceAccounts:fields.name"), cell: ({ row }) => row.original.name },
    {
      id: "prefix",
      header: t("serviceAccounts:keys.key"),
      cell: ({ row }) => (
        <span className="font-mono">
          {t("serviceAccounts:masked", { prefix: row.original.prefix, last4: row.original.last4 })}
        </span>
      ),
    },
    {
      id: "expiry",
      header: t("serviceAccounts:keys.expiry"),
      cell: ({ row }) => {
        const expired = new Date(row.original.expires_at) < new Date();
        return (
          <div className="flex flex-wrap items-center gap-2">
            <span className="tabular-nums">{formatDate(row.original.expires_at)}</span>
            {expired ? (
              <Badge variant="destructive">{t("serviceAccounts:keys.expired")}</Badge>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "lastUsed",
      header: t("serviceAccounts:fields.lastUsed"),
      cell: ({ row }) =>
        row.original.last_used_at
          ? formatDate(row.original.last_used_at)
          : t("serviceAccounts:neverUsed"),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1">
          <Button
            variant="ghost"
            size="sm"
            disabled={account.data?.status !== "active"}
            onClick={() => setGenerating(row.original)}
          >
            {t("serviceAccounts:keys.rotate")}
          </Button>
          <Button variant="ghost" size="sm" onClick={() => setRevoking(row.original)}>
            {t("serviceAccounts:keys.revoke")}
          </Button>
        </div>
      ),
    },
  ];
  return (
    <Sheet open onOpenChange={(open) => !open && onClose()}>
      <SheetContent showCloseButton={false} className="w-full overflow-y-auto sm:max-w-4xl">
        <SheetHeader>
          <div className="flex items-center justify-between gap-4">
            <SheetTitle>{account.data?.name ?? t("serviceAccounts:detail")}</SheetTitle>
            <Button variant="ghost" size="sm" onClick={onClose}>
              {t("common:actions.close")}
            </Button>
          </div>
          <SheetDescription>
            {account.data?.description || t("serviceAccounts:keys.description")}
          </SheetDescription>
        </SheetHeader>
        <div className="flex flex-col gap-4 px-6 pb-6">
          {account.isPending ? (
            <Skeleton className="h-12 w-full" />
          ) : account.error ? (
            <>
              <ErrorAlert error={account.error} />
              <Button variant="outline" onClick={() => void account.refetch()}>
                {t("common:actions.retry")}
              </Button>
            </>
          ) : account.data ? (
            <div className="flex items-center justify-between gap-2">
              <StatusBadge kind="member" status={account.data.status} />
              <Button
                variant="outline"
                nativeButton={false}
                render={
                  <Link
                    to="/t/$tenantSlug/audit"
                    params={{ tenantSlug: tenant }}
                    search={{ range: "7d", actor: id }}
                  />
                }
              >
                {t("serviceAccounts:audit")}
              </Button>
            </div>
          ) : null}
          <div className="flex items-center justify-between gap-4">
            <h2 className="font-medium">{t("serviceAccounts:keys.title")}</h2>
            <Button
              disabled={account.data?.status !== "active"}
              onClick={() => setGenerating("new")}
            >
              <KeyRoundIcon data-icon="inline-start" />
              {t("serviceAccounts:keys.generate")}
            </Button>
          </div>
          <DataTable
            columns={columns}
            data={keys.data?.items}
            isPending={keys.isPending}
            error={keys.error}
            onRetry={() => void keys.refetch()}
            getRowId={(key) => key.id}
            empty={{ icon: KeyRoundIcon, title: t("serviceAccounts:keys.empty") }}
          />
        </div>
        {generating ? (
          <LazyDialogBoundary
            load={loadCredentialDialog}
            onClose={() => setGenerating(null)}
            componentProps={{
              title: t(
                generating === "new"
                  ? "serviceAccounts:keys.generate"
                  : "serviceAccounts:keys.rotate",
              ),
              description:
                generating === "new"
                  ? t("serviceAccounts:keys.description")
                  : t("serviceAccounts:keys.rotateDescription", { name: generating.name }),
              rotate: generating !== "new",
              onClose: () => setGenerating(null),
              onCreate: async (values) => {
                const result = await api.serviceAccounts.createKey({
                  path: { service_account: id },
                  headers: { "X-OpenGent-Tenant": tenant },
                  body: {
                    name: values.name,
                    expires_in_days: values.expires_in_days,
                    ...(generating !== "new"
                      ? { rotate_from: generating.id, overlap_hours: values.overlap_hours ?? 24 }
                      : {}),
                  },
                });
                await Promise.all([
                  queryClient.invalidateQueries({
                    queryKey: serviceAccountKeys.detail(tenant, id),
                  }),
                  queryClient.invalidateQueries({ queryKey: serviceAccountKeys.list(tenant) }),
                ]);
                return result.token;
              },
            }}
          />
        ) : null}
        <ConfirmDialog
          open={revoking !== null}
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("serviceAccounts:keys.revoke")}
          description={t("serviceAccounts:keys.revokeDescription", { name: revoking?.name ?? "" })}
          confirmLabel={t("serviceAccounts:keys.revoke")}
          destructive
          onConfirm={async () => {
            if (revoking) await revoke.mutateAsync(revoking.id);
          }}
        />
      </SheetContent>
    </Sheet>
  );
}
