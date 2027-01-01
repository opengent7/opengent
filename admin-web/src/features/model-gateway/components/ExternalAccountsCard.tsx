import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon, UsersIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  externalAccountsQuery,
  type GatewayProvider,
  modelGatewayKeys,
  providerCapabilitiesQuery,
} from "~/features/model-gateway/api";
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

const EXTERNAL_ACCOUNTS_VIRTUAL_THRESHOLD = 50;
const EXTERNAL_ACCOUNT_ROW_HEIGHT = 48;
const EXTERNAL_ACCOUNTS_VIEWPORT_HEIGHT = 384;

type ExternalAccountItem = NonNullable<
  components["schemas"]["ModelGatewayExternalAccounts"]["accounts"]
>["accounts"][number];

function ExternalAccountsTable({ accounts }: { accounts: readonly ExternalAccountItem[] }) {
  const { t } = useTranslation("modelGateway");
  const {
    range,
    ref: scroller,
    enabled: virtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    accounts.length,
    EXTERNAL_ACCOUNT_ROW_HEIGHT,
    EXTERNAL_ACCOUNTS_VIEWPORT_HEIGHT,
    EXTERNAL_ACCOUNTS_VIRTUAL_THRESHOLD,
  );
  const visibleAccounts = virtualEnabled
    ? accounts.slice(range.startIndex, range.endIndex)
    : accounts;

  return (
    <Table
      aria-label={t("external.accounts.title")}
      containerRef={virtualEnabled ? scroller : undefined}
      containerClassName={virtualEnabled ? "max-h-96 overflow-y-auto" : undefined}
    >
      <TableHeader className={virtualEnabled ? "sticky top-0 z-10 bg-muted" : undefined}>
        <TableRow>
          <TableHead>{t("external.accounts.label")}</TableHead>
          <TableHead>{t("external.accounts.provider")}</TableHead>
          <TableHead>{t("external.accounts.status")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {virtualEnabled && range.topSpacer > 0 ? (
          <tr aria-hidden="true">
            <td colSpan={3} style={{ height: range.topSpacer, padding: 0 }} />
          </tr>
        ) : null}
        {visibleAccounts.map((a) => (
          <TableRow
            key={a.id}
            style={virtualEnabled ? { height: EXTERNAL_ACCOUNT_ROW_HEIGHT } : undefined}
          >
            <TableCell className="font-mono text-xs">{a.label || "—"}</TableCell>
            <TableCell>{a.provider || "—"}</TableCell>
            <TableCell>
              <StatusBadge kind="externalAccount" status={a.status} />
            </TableCell>
          </TableRow>
        ))}
        {virtualEnabled && range.bottomSpacer > 0 ? (
          <tr aria-hidden="true">
            <td colSpan={3} style={{ height: range.bottomSpacer, padding: 0 }} />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );
}

type ExternalAccountsCardProps = { tenant: string; provider: GatewayProvider };

export function ExternalAccountsCard({ tenant, provider }: ExternalAccountsCardProps) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const capability = caps.data?.items.find((c) => c.capability === "accounts.read");
  const supported = capability?.status === "supported";
  const accounts = useQuery({ ...externalAccountsQuery(tenant, provider.id), enabled: supported });
  const result = accounts.data;
  const report = result?.accounts;

  return (
    <Card data-testid="external-accounts-card">
      <CardHeader>
        <CardTitle>{t("external.accounts.title")}</CardTitle>
        {supported ? (
          <CardAction>
            <Button
              variant="outline"
              size="sm"
              onClick={() =>
                qc.invalidateQueries({
                  queryKey: modelGatewayKeys.external(tenant, provider.id, "accounts"),
                })
              }
            >
              <RefreshCwIcon data-icon="inline-start" />
              {t("external.refresh")}
            </Button>
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-sm">
        {caps.isPending || (supported && accounts.isPending) ? (
          <div
            className="flex flex-col gap-2"
            aria-busy="true"
            data-testid="external-accounts-loading"
          >
            <Skeleton className="h-8" />
            <Skeleton className="h-8" />
          </div>
        ) : caps.isError ? (
          <ErrorAlert error={caps.error} />
        ) : !supported ? (
          <p className="text-muted-foreground" data-testid="external-accounts-unavailable">
            {t("external.accounts.unavailable", {
              reason: t(`external.reasons.${capability?.reason ?? "not_offered"}`),
            })}
          </p>
        ) : accounts.isError ? (
          <ErrorAlert error={accounts.error} />
        ) : !result?.ok || !report ? (
          <p className="text-destructive" role="status">
            {t(`external.classes.${result?.error_class ?? "internal"}`)}
          </p>
        ) : (
          <>
            {report.accounts.length === 0 ? (
              <Empty>
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <UsersIcon />
                  </EmptyMedia>
                  <EmptyTitle>{t("external.accounts.empty")}</EmptyTitle>
                  <EmptyDescription>{t("external.accounts.description")}</EmptyDescription>
                </EmptyHeader>
              </Empty>
            ) : (
              <ExternalAccountsTable
                key={`${provider.id}:${report.accounts.map((a) => a.id).join("\u0000")}`}
                accounts={report.accounts}
              />
            )}
            {report.truncated ? (
              <p className="text-xs text-muted-foreground">{t("external.accounts.truncated")}</p>
            ) : null}
            <p className="text-xs text-muted-foreground">
              {t("external.observedAt", { time: formatDateTime(report.observed_at) })}
              {report.backend_version
                ? t("listSeparator") +
                  t("external.backendVersion", { version: report.backend_version })
                : null}
              {report.warnings?.includes("version_mismatch") ? (
                <span className="text-destructive">
                  {t("listSeparator")}
                  {t("external.versionMismatch")}
                </span>
              ) : null}
            </p>
          </>
        )}
      </CardContent>
    </Card>
  );
}
