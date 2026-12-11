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

type Result = components["schemas"]["EgressReapply"];
type Status = components["schemas"]["EgressReapplyItem"]["status"];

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
  const count = (s: Status) => result?.items.filter((x) => x.status === s).length ?? 0;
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
          {result && result.items.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("reapply.empty")}</p>
          ) : null}
          {result && result.items.length > 0 ? (
            <>
              <p className="text-xs text-muted-foreground tabular-nums">
                {t("reapply.summary", {
                  applied: count("applied"),
                  notRunning: count("not_running"),
                  unsupported: count("unsupported"),
                  failed: count("failed"),
                })}
              </p>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("reapply.columns.instance")}</TableHead>
                    <TableHead>{t("reapply.columns.state")}</TableHead>
                    <TableHead>{t("reapply.columns.result")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {result.items.map((it) => (
                    <TableRow key={it.instance_id}>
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
                </TableBody>
              </Table>
            </>
          ) : null}
        </CardContent>
      ) : null}
    </Card>
  );
}
