import { useQuery } from "@tanstack/react-query";
import { PackageIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { backoffPollInterval } from "~/api/polling";
import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import { Spinner } from "~/components/ui/spinner";
import { runtimeVerificationsPageQuery } from "~/features/platform/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type GateCoverageStatus = "passed" | "failed" | "not_run" | "blocked";

export const VERIFICATION_POLL_INTERVAL_MS = 3_000;

function coverageBadgeVariant(status: GateCoverageStatus): "secondary" | "destructive" | "outline" {
  if (status === "passed") return "secondary";
  if (status === "failed" || status === "blocked") return "destructive";
  return "outline";
}

type RuntimeVerificationsDialogProps = { version: string; onClose: () => void };

export function RuntimeVerificationsDialog({ version, onClose }: RuntimeVerificationsDialogProps) {
  const { t, i18n } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery({
    ...runtimeVerificationsPageQuery(version, cursor),
    refetchInterval: (q) =>
      backoffPollInterval(
        cursor === undefined &&
          q.state.data?.items.some((v) => v.status === "pending" || v.status === "running")
          ? VERIFICATION_POLL_INTERVAL_MS
          : false,
        q,
      ),
  });
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "runtime_verifications", version },
  );
  const hasActive =
    cursor === undefined &&
    Boolean(query.data?.items.some((v) => v.status === "pending" || v.status === "running"));
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[85dvh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{t("platform:verification.reportsTitle", { version })}</DialogTitle>
          {hasActive ? (
            <p
              className="flex items-center gap-1.5 text-xs text-muted-foreground"
              data-testid="verification-auto-refresh"
            >
              <Spinner className="size-3" />
              {t("platform:verification.autoRefreshing")}
            </p>
          ) : null}
        </DialogHeader>
        <DataTable
          columns={[
            {
              id: "report",
              header: t("platform:verification.report"),
              cell: ({ row }) => (
                <div className="flex flex-col gap-3 py-1 whitespace-normal">
                  <div className="flex flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <StatusBadge kind="verification" status={row.original.status} />
                      {row.original.report.coverage ? (
                        <>
                          <Badge
                            variant={coverageBadgeVariant(row.original.report.coverage.selfcheck)}
                          >
                            {t("platform:verification.coverage.selfcheck")}:{" "}
                            {t(
                              `platform:verification.coverage.states.${row.original.report.coverage.selfcheck}`,
                            )}
                          </Badge>
                          <Badge
                            variant={coverageBadgeVariant(row.original.report.coverage.gate_b)}
                          >
                            {t("platform:verification.coverage.gate_b")}:{" "}
                            {t(
                              `platform:verification.coverage.states.${row.original.report.coverage.gate_b}`,
                            )}
                          </Badge>
                        </>
                      ) : null}
                    </div>
                    <p className="text-muted-foreground">
                      {formatDateTime(row.original.created_at)}
                      {row.original.finished_at
                        ? t("platform:verification.finished", {
                            date: formatDateTime(row.original.finished_at),
                          })
                        : null}
                      {row.original.report.duration_ms !== undefined
                        ? t("platform:verification.duration", {
                            duration: formatNumber(row.original.report.duration_ms),
                          })
                        : null}
                    </p>
                  </div>
                  <div className="flex flex-col gap-3">
                    {row.original.error ? (
                      <p className="text-destructive">
                        {t("platform:verification.failure", { error: row.original.error })}
                      </p>
                    ) : null}
                    {row.original.report.checks.length === 0 ? (
                      <p className="text-muted-foreground">{t("platform:verification.noChecks")}</p>
                    ) : (
                      <dl className="flex flex-col gap-3">
                        {row.original.report.checks.map((check) => (
                          <div key={check.name} className="flex flex-col gap-1">
                            <dt className="flex items-center gap-2">
                              <span>
                                {i18n.exists(`platform:verification.checks.${check.name}`)
                                  ? t(`platform:verification.checks.${check.name}` as never)
                                  : check.name}
                              </span>
                              <StatusBadge kind="verificationCheck" status={check.status} />
                            </dt>
                            <dd className="text-muted-foreground">{check.detail}</dd>
                          </div>
                        ))}
                      </dl>
                    )}
                  </div>
                </div>
              ),
            },
          ]}
          data={query.data?.items}
          isPending={query.isPending}
          isRefreshing={query.isFetching && !query.isPending && query.isPlaceholderData}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(r) => r.id}
          pagination={pagination}
          empty={{ icon: PackageIcon, title: t("platform:verification.empty") }}
        />
      </DialogContent>
    </Dialog>
  );
}
