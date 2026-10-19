import { useQuery } from "@tanstack/react-query";
import { PackageIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { runtimeVerificationsQuery } from "~/features/platform/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type RuntimeVerificationsDialogProps = { version: string; onClose: () => void };

export function RuntimeVerificationsDialog({ version, onClose }: RuntimeVerificationsDialogProps) {
  const { t, i18n } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(runtimeVerificationsQuery(version));
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[85dvh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{t("platform:verification.reportsTitle", { version })}</DialogTitle>
          <DialogDescription>{t("platform:verification.reportsHelp")}</DialogDescription>
        </DialogHeader>
        <DataTable
          columns={[
            {
              id: "report",
              header: t("platform:verification.report"),
              cell: ({ row }) => (
                <Card>
                  <CardHeader>
                    <CardTitle>
                      <StatusBadge kind="verification" status={row.original.status} />
                    </CardTitle>
                    <CardDescription>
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
                    </CardDescription>
                  </CardHeader>
                  <CardContent className="flex flex-col gap-3">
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
                  </CardContent>
                </Card>
              ),
            },
          ]}
          data={query.data}
          isPending={query.isPending}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(r) => r.id}
          empty={{ icon: PackageIcon, title: t("platform:verification.empty") }}
        />
      </DialogContent>
    </Dialog>
  );
}
