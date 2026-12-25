import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { capKeys } from "~/features/capabilities/api";
import { configKeys } from "~/features/config/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type EgressConfirmDialogProps = {
  tenant: string;
  kind: "mcp" | "plugin";
  id: string;
  name: string;
  onClose: () => void;
};

export function EgressConfirmDialog({ tenant, kind, id, name, onClose }: EgressConfirmDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const query = useQuery({
    queryKey: capKeys.egress(tenant, kind, id),
    queryFn: ({ signal }) =>
      kind === "mcp"
        ? api.mcpServers.getEgress({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { mcp_server: id },
            signal,
          })
        : api.agentPlugins.getEgress({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { plugin: id },
            signal,
          }),
  });
  const missing = (query.data?.items ?? [])
    .filter((x) => x.status === "missing")
    .map((x) => x.domain);
  const [picked, setPicked] = useState<string[] | null>(null);
  const chosen = picked ?? missing;
  const [error, setError] = useState<unknown>(null);
  const allow = useApiMutation({
    mutationFn: () =>
      kind === "mcp"
        ? api.mcpServers.allowEgress({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { mcp_server: id },
            body: { domains: chosen },
          })
        : api.agentPlugins.allowEgress({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { plugin: id },
            body: { domains: chosen },
          }),
    invalidate: [
      capKeys.kind(tenant, kind),
      capKeys.assignmentLists(tenant),
      configKeys.egress(tenant),
    ],
    success: t("capabilities:egress.confirmed"),
    onSuccess: onClose,
    toastError: false,
  });
  return (
    <Dialog open onOpenChange={(o) => !o && !allow.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:egress.title", { name })}</DialogTitle>
        </DialogHeader>
        {error ? <ErrorAlert error={error} /> : null}
        {query.isPending ? (
          <Skeleton className="h-24" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : (
          <ul className="flex flex-col gap-2" aria-label={t("capabilities:egress.domains")}>
            {query.data.items.map((x) => (
              <li key={`${x.domain}:${x.port}`} className="flex items-center justify-between gap-2">
                {x.status === "missing" ? (
                  <Field orientation="horizontal" className="w-auto">
                    <Checkbox
                      id={`egress-${x.domain}-${x.port}`}
                      checked={chosen.includes(x.domain)}
                      onCheckedChange={(c) =>
                        setPicked(c ? [...chosen, x.domain] : chosen.filter((d) => d !== x.domain))
                      }
                    />
                    <FieldLabel
                      htmlFor={`egress-${x.domain}-${x.port}`}
                      className="font-mono font-normal"
                    >
                      {x.domain}:{x.port}
                    </FieldLabel>
                  </Field>
                ) : (
                  <span className="font-mono text-xs">
                    {x.domain}:{x.port}
                  </span>
                )}
                <Badge
                  variant={
                    x.status === "allowed"
                      ? "secondary"
                      : x.status === "denied"
                        ? "destructive"
                        : "outline"
                  }
                >
                  {t(`capabilities:egress.statuses.${x.status}`)}
                </Badge>
              </li>
            ))}
          </ul>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={allow.isPending} onClick={onClose}>
            {t("common:actions.close")}
          </Button>
          <Button
            disabled={chosen.length === 0 || allow.isPending}
            onClick={() => {
              setError(null);
              allow.mutate(undefined, { onError: setError });
            }}
          >
            {allow.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:egress.allow", { count: chosen.length })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
