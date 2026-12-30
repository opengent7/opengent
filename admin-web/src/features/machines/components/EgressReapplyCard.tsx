import type { components } from "@opengent/sdk";
import { useMutation } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { tenantHeaders } from "~/features/machines/api";
import { isPoolTenant } from "~/features/machines/pool";
import { useRowWindow } from "~/hooks/useRowWindow";

type Result = components["schemas"]["EgressReapply"];
type Status = components["schemas"]["EgressReapplyItem"]["status"];

const EGRESS_ROW_HEIGHT = 48;

const STATUS_VARIANT: Record<Status, "default" | "secondary" | "outline" | "destructive"> = {
  applied: "default",
  not_running: "secondary",
  unsupported: "outline",
  failed: "destructive",
};

type EgressReapplyCardProps = { tenant: string; targetId: string };

export function EgressReapplyCard({ tenant, targetId }: EgressReapplyCardProps) {
  const { t } = useTranslation("sandboxSwitches");
  const run = useMutation({
    mutationFn: () =>
      api.targets.reapplySandboxEgress({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
      }),
  });
  const result: Result | undefined = run.data;
  const items = result?.items ?? [];
  const {
    range: rows,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLDivElement>(items.length, EGRESS_ROW_HEIGHT);
  let applied = 0;
  let notRunning = 0;
  let unsupported = 0;
  let failed = 0;
  for (const item of items) {
    if (item.status === "applied") applied += 1;
    else if (item.status === "not_running") notRunning += 1;
    else if (item.status === "unsupported") unsupported += 1;
    else if (item.status === "failed") failed += 1;
  }
  const visible = items.slice(rows.startIndex, rows.endIndex);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("reapply.title")}</CardTitle>
        <CardAction>
          <Button variant="outline" size="sm" disabled={run.isPending} onClick={() => run.mutate()}>
            {run.isPending ? <Spinner data-icon="inline-start" /> : null}
            {run.isPending ? t("reapply.running") : t("reapply.action")}
          </Button>
        </CardAction>
      </CardHeader>
      {run.isError || result ? (
        <CardContent className="flex flex-col gap-3">
          {run.isError ? <ErrorAlert error={run.error} /> : null}
          {result && !result.supported ? (
            <Alert>
              <AlertDescription>{t("reapply.unsupported")}</AlertDescription>
            </Alert>
          ) : null}
          {result && items.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("reapply.empty")}</p>
          ) : null}
          {result && items.length > 0 ? (
            <>
              <p className="text-xs text-muted-foreground tabular-nums">
                {t("reapply.summary", {
                  applied,
                  notRunning,
                  unsupported,
                  failed,
                })}
              </p>
              <Table
                containerRef={scroller}
                containerClassName={enabled ? "max-h-[400px] overflow-y-auto" : undefined}
              >
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("reapply.columns.instance")}</TableHead>
                    <TableHead>{t("reapply.columns.state")}</TableHead>
                    <TableHead>{t("reapply.columns.result")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {rows.topSpacer > 0 ? (
                    <tr aria-hidden="true">
                      <td colSpan={3} style={{ height: rows.topSpacer, padding: 0 }} />
                    </tr>
                  ) : null}
                  {visible.map((it) => (
                    <TableRow
                      key={it.instance_id}
                      style={enabled ? { height: EGRESS_ROW_HEIGHT } : undefined}
                    >
                      <TableCell>
                        {isPoolTenant(tenant) ? (
                          <span className="font-medium">{it.name}</span>
                        ) : (
                          <Link
                            to="/t/$tenantSlug/instances/$instanceId"
                            params={{ tenantSlug: tenant, instanceId: it.instance_id }}
                            className="font-medium hover:underline"
                          >
                            {it.name}
                          </Link>
                        )}{" "}
                        <span className="font-mono text-xs text-muted-foreground">
                          {it.instance_id}
                        </span>
                      </TableCell>
                      <TableCell>
                        <StatusBadge kind="instance" status={it.state} />
                      </TableCell>
                      <TableCell>
                        <Badge variant={STATUS_VARIANT[it.status]}>
                          {t(`reapply.status.${it.status}`)}
                        </Badge>
                        {it.message ? (
                          <span className="ml-2 text-xs text-muted-foreground">{it.message}</span>
                        ) : null}
                      </TableCell>
                    </TableRow>
                  ))}
                  {rows.bottomSpacer > 0 ? (
                    <tr aria-hidden="true">
                      <td colSpan={3} style={{ height: rows.bottomSpacer, padding: 0 }} />
                    </tr>
                  ) : null}
                </TableBody>
              </Table>
            </>
          ) : null}
        </CardContent>
      ) : null}
    </Card>
  );
}
