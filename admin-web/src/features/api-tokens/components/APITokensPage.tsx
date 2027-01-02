import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon, PlusIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { apiTokenKeys, myAPITokensQuery } from "~/features/api-tokens/api";
import { useMe } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

const loadCredentialDialog = () =>
  import("~/features/api-tokens/components/CredentialDialog").then((m) => ({
    default: m.CredentialDialog,
  }));

type ApiToken = components["schemas"]["ApiToken"];

export function APITokensPage() {
  const { t } = useTranslation(["apiTokens", "common"]);
  const { user } = useMe();
  const queryClient = useQueryClient();
  const query = useQuery(myAPITokensQuery(user.id));
  const { formatDateTime } = useTimeZoneFormats();
  const [creating, setCreating] = useState(false);
  const [revoking, setRevoking] = useState<ApiToken | null>(null);
  const revoke = useApiMutation({
    mutationFn: (token: string) => api.me.revokeMyAPIToken({ path: { token } }),
    invalidate: [apiTokenKeys.list(user.id)],
    success: t("apiTokens:revoked"),
  });
  const columns: ColumnDef<ApiToken>[] = [
    { accessorKey: "name", header: t("apiTokens:fields.name") },
    {
      id: "token",
      header: t("apiTokens:fields.token"),
      cell: ({ row }) => (
        <span className="font-mono">
          {row.original.prefix}…{row.original.last4}
        </span>
      ),
    },
    {
      id: "scopes",
      header: t("apiTokens:fields.scopes"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.scopes.map((scope) => (
            <Badge key={scope} variant="secondary">
              {t(`apiTokens:scopes.${scope}`)}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "expiry",
      header: t("apiTokens:fields.expiresAt"),
      cell: ({ row }) => {
        const expired = new Date(row.original.expires_at) < new Date();
        return (
          <div className="flex flex-wrap items-center gap-2">
            <span className="tabular-nums">{formatDateTime(row.original.expires_at)}</span>
            {expired ? <Badge variant="destructive">{t("apiTokens:expired")}</Badge> : null}
          </div>
        );
      },
    },
    {
      id: "lastUsed",
      header: t("apiTokens:fields.lastUsed"),
      cell: ({ row }) =>
        row.original.last_used_at
          ? formatDateTime(row.original.last_used_at)
          : t("apiTokens:neverUsed"),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) => (
        <Button variant="ghost" size="sm" onClick={() => setRevoking(row.original)}>
          {t("apiTokens:revoke.action")}
        </Button>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("apiTokens:title")}
        actions={
          <Button onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("apiTokens:create")}
          </Button>
        }
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(token) => token.id}
        empty={{
          icon: KeyRoundIcon,
          title: t("apiTokens:empty.title"),
          description: t("apiTokens:empty.description"),
          action: <Button onClick={() => setCreating(true)}>{t("apiTokens:create")}</Button>,
        }}
      />
      {creating ? (
        <LazyDialogBoundary
          load={loadCredentialDialog}
          onClose={() => setCreating(false)}
          componentProps={{
            title: t("apiTokens:create"),
            description: t("apiTokens:description"),
            showScopes: true,
            onClose: () => setCreating(false),
            onCreate: async ({ name, scopes, expires_in_days }) => {
              const result = await api.me.createMyAPIToken({
                body: { name, scopes, expires_in_days },
              });
              void queryClient.invalidateQueries({ queryKey: apiTokenKeys.list(user.id) });
              return result.token;
            },
          }}
        />
      ) : null}
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(open) => !open && setRevoking(null)}
        title={t("apiTokens:revoke.title")}
        description={t("apiTokens:revoke.description", { name: revoking?.name ?? "" })}
        confirmLabel={t("apiTokens:revoke.action")}
        destructive
        onConfirm={async () => {
          if (revoking) await revoke.mutateAsync(revoking.id);
        }}
      />
    </div>
  );
}
