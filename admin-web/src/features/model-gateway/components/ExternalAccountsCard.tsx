import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon, UsersIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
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
import { formatDateTime } from "~/lib/format";

type ExternalAccountsCardProps = { tenant: string; provider: GatewayProvider };

/**
 * 外部连接的"外部账号"（accounts.read，dedicated 级别，plan §6.1.1 PR E.5）：后端的上游账户 / 渠道，经 Gateway 实时读取。按产品决定
 * 161 只显示脱敏后的名称、供应商与状态（服务端只返回白名单字段，这里也不显示其余字段）。能力不可用时说明原因、不调用后端。
 */
export function ExternalAccountsCard({ tenant, provider }: ExternalAccountsCardProps) {
  const { t } = useTranslation("modelGateway");
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const capability = caps.data?.items.find((c) => c.capability === "accounts.read");
  const supported = capability?.status === "supported";
  const accounts = useQuery({ ...externalAccountsQuery(tenant, provider.id), enabled: supported });
  const result = accounts.data;
  const report = result?.accounts;

  return (
    <Card data-testid="external-accounts-card">
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1.5">
          <CardTitle>{t("external.accounts.title")}</CardTitle>
          <CardDescription>{t("external.accounts.description")}</CardDescription>
        </div>
        {supported ? (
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
              <Table aria-label={t("external.accounts.title")}>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("external.accounts.label")}</TableHead>
                    <TableHead>{t("external.accounts.provider")}</TableHead>
                    <TableHead>{t("external.accounts.status")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {report.accounts.map((a) => (
                    <TableRow key={a.id}>
                      <TableCell className="font-mono text-xs">{a.label || "—"}</TableCell>
                      <TableCell>{a.provider || "—"}</TableCell>
                      <TableCell>
                        <StatusBadge kind="externalAccount" status={a.status} />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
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
