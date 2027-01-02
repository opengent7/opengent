import { useQuery } from "@tanstack/react-query";
import { memo, useLayoutEffect, useRef, useState } from "react";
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
import { useRowWindow } from "~/hooks/useRowWindow";

const EGRESS_ROW_HEIGHT = 36;
const EGRESS_VIEWPORT_HEIGHT = 320;
const EGRESS_VIRTUAL_THRESHOLD = 50;

type EgressItem = {
  domain: string;
  port: number;
  status: "allowed" | "denied" | "missing";
};

type EgressDomainRowProps = {
  item: EgressItem;
  checked: boolean;
  onToggle: (domain: string, checked: boolean) => void;
};

const EgressDomainRow = memo(function EgressDomainRow({
  item: x,
  checked,
  onToggle,
}: EgressDomainRowProps) {
  const { t } = useTranslation("capabilities");
  const endpoint = `${x.domain}:${x.port}`;
  return (
    <li className="flex h-9 shrink-0 items-center justify-between gap-2">
      {x.status === "missing" ? (
        <Field orientation="horizontal" className="min-w-0 flex-1">
          <Checkbox
            id={`egress-${x.domain}-${x.port}`}
            checked={checked}
            onCheckedChange={(c) => onToggle(x.domain, Boolean(c))}
          />
          <FieldLabel
            htmlFor={`egress-${x.domain}-${x.port}`}
            className="min-w-0 flex-1 font-mono font-normal"
            title={endpoint}
          >
            <span className="truncate">{endpoint}</span>
          </FieldLabel>
        </Field>
      ) : (
        <span className="min-w-0 flex-1 truncate font-mono text-xs" title={endpoint}>
          {endpoint}
        </span>
      )}
      <Badge
        className="shrink-0"
        variant={
          x.status === "allowed" ? "secondary" : x.status === "denied" ? "destructive" : "outline"
        }
      >
        {t(`egress.statuses.${x.status}`)}
      </Badge>
    </li>
  );
});

function EgressDomainList({
  items,
  chosenSet,
  onToggle,
}: {
  items: readonly EgressItem[];
  chosenSet: ReadonlySet<string>;
  onToggle: (domain: string, checked: boolean) => void;
}) {
  const { t } = useTranslation("capabilities");
  const {
    range,
    ref: scrollerRef,
    enabled: windowed,
  } = useRowWindow<HTMLDivElement>(
    items.length,
    EGRESS_ROW_HEIGHT,
    EGRESS_VIEWPORT_HEIGHT,
    EGRESS_VIRTUAL_THRESHOLD,
  );
  const visibleItems = windowed ? items.slice(range.startIndex, range.endIndex) : items;
  if (!windowed) {
    return (
      <ul className="flex flex-col" aria-label={t("egress.domains")}>
        {items.map((x) => (
          <EgressDomainRow
            key={`${x.domain}:${x.port}`}
            item={x}
            checked={x.status === "missing" && chosenSet.has(x.domain)}
            onToggle={onToggle}
          />
        ))}
      </ul>
    );
  }
  return (
    <div ref={scrollerRef} className="max-h-80 overflow-y-auto pr-1">
      {range.topSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: range.topSpacer, flexShrink: 0 }} />
      ) : null}
      <ul className="flex flex-col" aria-label={t("egress.domains")}>
        {visibleItems.map((x) => (
          <EgressDomainRow
            key={`${x.domain}:${x.port}`}
            item={x}
            checked={x.status === "missing" && chosenSet.has(x.domain)}
            onToggle={onToggle}
          />
        ))}
      </ul>
      {range.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: range.bottomSpacer, flexShrink: 0 }} />
      ) : null}
    </div>
  );
}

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
  const items = (query.data?.items ?? []) as EgressItem[];
  const missingSet = new Set<string>();
  for (let i = 0; i < items.length; i++) {
    const item = items[i]!;
    if (item.status === "missing") missingSet.add(item.domain);
  }
  const [picked, setPicked] = useState<ReadonlySet<string> | null>(null);
  const chosenSet = picked ?? missingSet;
  const missingRef = useRef<ReadonlySet<string>>(missingSet);
  useLayoutEffect(() => {
    missingRef.current = missingSet;
  });
  const [handleToggle] = useState(
    () => (domain: string, checked: boolean) =>
      setPicked((prev) => {
        const next = new Set(prev ?? missingRef.current);
        if (checked) next.add(domain);
        else next.delete(domain);
        return next;
      }),
  );

  const [error, setError] = useState<unknown>(null);
  const allow = useApiMutation({
    mutationFn: () => {
      const domains = [...chosenSet];
      return kind === "mcp"
        ? api.mcpServers.allowEgress({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { mcp_server: id },
            body: { domains },
          })
        : api.agentPlugins.allowEgress({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { plugin: id },
            body: { domains },
          });
    },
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
          <EgressDomainList items={items} chosenSet={chosenSet} onToggle={handleToggle} />
        )}
        <DialogFooter>
          <Button variant="outline" disabled={allow.isPending} onClick={onClose}>
            {t("common:actions.close")}
          </Button>
          <Button
            disabled={chosenSet.size === 0 || allow.isPending}
            onClick={() => {
              setError(null);
              allow.mutate(undefined, { onError: setError });
            }}
          >
            {allow.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:egress.allow", { count: chosenSet.size })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
