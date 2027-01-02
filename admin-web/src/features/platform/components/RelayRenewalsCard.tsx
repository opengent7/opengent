import type { ColumnDef } from "@tanstack/react-table";
import type { UseQueryResult } from "@tanstack/react-query";
import { KeyRoundIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { expiresSoon, type RelayCertRenewal, relayKeys } from "~/features/platform/relay";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

export type RenewalsPageData = {
  items: RelayCertRenewal[];
  next_page_token?: string;
};

export type RelayRenewalsCardProps = {
  manual: boolean;
  query: UseQueryResult<RenewalsPageData>;
  openOnly: boolean;
  onOpenOnlyChange: (openOnly: boolean) => void;
  cursor: string | undefined;
  onCursorChange: (cursor: string | undefined) => void;
};

export function RelayRenewalsCard({
  manual,
  query,
  openOnly,
  onOpenOnlyChange,
  cursor,
  onCursorChange,
}: RelayRenewalsCardProps) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const pagination = useCursorPage(
    cursor,
    onCursorChange,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "relay_cert_renewals", openOnly },
  );
  const [deciding, setDeciding] = useState<{ renewal: RelayCertRenewal; approve: boolean } | null>(
    null,
  );
  const decide = useApiMutation({
    mutationFn: ({ renewal, approve }: { renewal: RelayCertRenewal; approve: boolean }) =>
      approve
        ? api.platform.approveRelayCertRenewal({ path: { renewal: renewal.id } })
        : api.platform.rejectRelayCertRenewal({ path: { renewal: renewal.id } }),
    invalidate: [relayKeys.renewals()],
    success: t("platform:relay.decided"),
    toastError: false,
  });
  const items = query.data?.items;
  const urgent = (items ?? []).some(
    (r) => r.status === "pending" && expiresSoon(r.current_not_after),
  );
  if (!manual && !openOnly && !cursor && (items?.length ?? 0) === 0 && !query.isError) return null;
  const columns: ColumnDef<RelayCertRenewal>[] = [
    {
      id: "relay",
      header: t("platform:relay.relayName"),
      cell: ({ row }) => <span className="font-mono">{row.original.relay_name}</span>,
    },
    {
      id: "status",
      header: t("platform:relay.status"),
      cell: ({ row }) => <StatusBadge kind="relayRenewal" status={row.original.status} />,
    },
    {
      id: "expires",
      header: t("platform:relay.currentNotAfter"),
      cell: ({ row }) => {
        const r = row.original;
        if (!r.current_not_after) return "—";
        return (
          <span className="flex items-center gap-2 tabular-nums">
            {formatDateTime(r.current_not_after)}
            {r.status === "pending" && expiresSoon(r.current_not_after) ? (
              <Badge variant="destructive">{t("platform:relay.expiresSoon")}</Badge>
            ) : null}
          </span>
        );
      },
    },
    {
      id: "requests",
      header: t("platform:relay.requests"),
      cell: ({ row }) => (
        <span className="tabular-nums">
          {t("platform:relay.requestCount", {
            count: row.original.request_count,
            at: formatDateTime(row.original.last_requested_at),
          })}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) =>
        row.original.status === "pending" ? (
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                decide.reset();
                setDeciding({ renewal: row.original, approve: true });
              }}
            >
              {t("platform:relay.approve")}
            </Button>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => {
                decide.reset();
                setDeciding({ renewal: row.original, approve: false });
              }}
            >
              {t("platform:relay.reject")}
            </Button>
          </div>
        ) : null,
    },
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("platform:relay.renewalsTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {urgent ? (
          <Alert variant="destructive">
            <TriangleAlertIcon />
            <AlertDescription>{t("platform:relay.urgent")}</AlertDescription>
          </Alert>
        ) : null}
        <DataTable
          columns={columns}
          data={items}
          isPending={query.isPending}
          isRefreshing={query.isFetching && query.isPlaceholderData}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(r) => r.id}
          pagination={pagination}
          toolbar={
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("platform:relay.status")}
              value={[openOnly ? "open" : "all"]}
              onValueChange={(v) => {
                const next = v[0];
                if (next === "open" || next === "all") {
                  onOpenOnlyChange(next === "open");
                  onCursorChange(undefined);
                }
              }}
            >
              <ToggleGroupItem value="all">{t("platform:relay.allRenewals")}</ToggleGroupItem>
              <ToggleGroupItem value="open">{t("platform:relay.openOnly")}</ToggleGroupItem>
            </ToggleGroup>
          }
          empty={{
            icon: KeyRoundIcon,
            title: t(
              openOnly ? "platform:relay.renewalsEmptyOpen" : "platform:relay.renewalsEmpty",
            ),
          }}
        />
      </CardContent>
      {deciding ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setDeciding(null);
              decide.reset();
            }
          }}
          title={t(deciding.approve ? "platform:relay.approve" : "platform:relay.reject")}
          description={t(
            deciding.approve ? "platform:relay.approveHelp" : "platform:relay.rejectHelp",
            {
              relay: deciding.renewal.relay_name,
            },
          )}
          error={decide.error ? <ErrorAlert error={decide.error} /> : null}
          confirmLabel={t(deciding.approve ? "platform:relay.approve" : "platform:relay.reject")}
          destructive={!deciding.approve}
          onConfirm={() => decide.mutateAsync(deciding)}
        />
      ) : null}
    </Card>
  );
}
