import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RefreshCwIcon, ShieldCheckIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { type McpProxyStatusFilter, mcpRequestsQuery } from "~/features/capabilities/api";
import {
  MCP_PROXY_STATUSES,
  McpProxyRequestsTable,
} from "~/features/capabilities/components/McpProxyRequestsTable";
import { OptionSelect } from "~/features/config/components/OptionSelect";

type Mcp = components["schemas"]["McpServer"];

const ALL_STATUS = "__all__";

type McpProxyAuditSheetProps = {
  tenant: string;
  mcp: Mcp;
  onClose: () => void;
};

export function McpProxyAuditSheet({ tenant, mcp, onClose }: McpProxyAuditSheetProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [status, setStatus] = useState<McpProxyStatusFilter | undefined>(undefined);
  const [pageStack, setPageStack] = useState<(string | undefined)[]>([undefined]);
  const currentToken = pageStack[pageStack.length - 1];

  const query = useQuery(mcpRequestsQuery(tenant, mcp.id, { status, pageToken: currentToken }));
  const items = query.data?.items ?? [];
  const nextToken = query.isPlaceholderData ? undefined : query.data?.next_page_token;

  return (
    <Sheet open onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="w-full sm:max-w-4xl">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <ShieldCheckIcon className="size-4 text-muted-foreground" />
            {t("capabilities:proxyAudit.title", { name: mcp.name })}
          </SheetTitle>
          <SheetDescription>{t("capabilities:proxyAudit.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex flex-1 flex-col gap-3 overflow-y-auto px-4 pb-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <OptionSelect
              className="w-40"
              label={t("capabilities:proxyAudit.statusFilter")}
              value={status ?? ALL_STATUS}
              options={[
                { value: ALL_STATUS, label: t("capabilities:proxyAudit.allStatuses") },
                ...MCP_PROXY_STATUSES.map((s) => ({
                  value: s,
                  label: t(`capabilities:proxyAudit.statuses.${s}`),
                })),
              ]}
              onChange={(v) => {
                setStatus(v === ALL_STATUS ? undefined : (v as McpProxyStatusFilter));
                setPageStack([undefined]);
              }}
            />
            <Button
              size="sm"
              variant="outline"
              disabled={query.isFetching}
              onClick={() => void query.refetch()}
            >
              {query.isFetching ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <RefreshCwIcon data-icon="inline-start" />
              )}
              {t("capabilities:proxyAudit.refresh")}
            </Button>
          </div>
          {query.isPending ? (
            <Skeleton className="h-48" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
          ) : (
            <McpProxyRequestsTable
              items={items}
              isFetching={query.isFetching}
              hasPrev={pageStack.length > 1}
              hasNext={Boolean(nextToken && nextToken !== pageStack.at(-1))}
              onPrev={() => setPageStack((s) => (s.length > 1 ? s.slice(0, -1) : s))}
              onNext={() =>
                nextToken && setPageStack((s) => (s.at(-1) === nextToken ? s : [...s, nextToken]))
              }
            />
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
