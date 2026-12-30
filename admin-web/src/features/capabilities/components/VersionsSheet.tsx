import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { capKeys } from "~/features/capabilities/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes } from "~/lib/format";

type Source = components["schemas"]["PackageSource"];
type ScanStatus = components["schemas"]["SkillScanStatus"];
type ScanReport = components["schemas"]["SkillScanReport"];
type Version = {
  id: string;
  version: number;
  sha256: string;
  size_bytes: number;
  source: Source;
  git_commit: string;
  created_at: string;
  approved?: boolean;
  scan_status?: ScanStatus;
  scan_report?: ScanReport;
};

const VERSIONS_BATCH_SIZE = 50;

const SCAN_BADGE_VARIANT: Record<ScanStatus, "secondary" | "outline" | "destructive"> = {
  pending: "outline",
  clean: "secondary",
  warn: "outline",
  high: "destructive",
};
type VersionsSheetProps = {
  tenant: string;
  kind: "skill" | "plugin";
  id: string;
  name: string;
  current: number;
  onClose: () => void;
  onReview?: (version: components["schemas"]["AgentPluginVersion"]) => void;
  onUpload?: () => void;
};

export function VersionsSheet({
  tenant,
  kind,
  id,
  name,
  current,
  onClose,
  onReview,
  onUpload,
}: VersionsSheetProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["capabilities", "common"]);
  const scopeKey = `${tenant}:${kind}:${id}`;
  const [expandedFindings, setExpandedFindings] = useState<Record<string, boolean>>({});
  const [batchState, setBatchState] = useState<{ key: string; count: number }>({
    key: scopeKey,
    count: VERSIONS_BATCH_SIZE,
  });
  const query = useQuery({
    queryKey: capKeys.versions(tenant, kind, id),
    queryFn: ({ signal }) =>
      kind === "skill"
        ? api.skills.listVersions({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { skill: id },
            signal,
          })
        : api.agentPlugins.listVersions({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { plugin: id },
            signal,
          }),
  });
  const items = (query.data?.items ?? []) as Version[];
  const visibleCount = batchState.key === scopeKey ? batchState.count : VERSIONS_BATCH_SIZE;
  const baseSlice = items.slice(0, visibleCount);
  const currentInSlice = baseSlice.some((v) => v.version === current);
  const currentItem = currentInSlice ? undefined : items.find((v) => v.version === current);
  const visibleItems = currentItem ? [currentItem, ...baseSlice] : baseSlice;
  const hasMore = items.length > visibleItems.length;
  return (
    <Sheet open onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="sm:max-w-lg">
        <SheetHeader>
          <SheetTitle>{t("capabilities:versions.title", { name })}</SheetTitle>
          <SheetDescription>{t("capabilities:versions.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex flex-1 flex-col gap-3 overflow-y-auto px-4 pb-4">
          {query.isPending ? (
            <Skeleton className="h-32" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} />
          ) : items.length === 0 ? (
            <div className="flex flex-col items-start gap-2">
              <p className="text-xs text-muted-foreground">{t("capabilities:versions.empty")}</p>
              {onUpload ? (
                <Button size="sm" variant="outline" onClick={onUpload}>
                  {t("capabilities:uploadVersion")}
                </Button>
              ) : null}
            </div>
          ) : (
            <div className="flex flex-col gap-3">
              {visibleItems.map((v) => {
                const findingsExpanded = expandedFindings[v.id] ?? v.version === current;
                return (
                  <div
                    key={v.id}
                    className="flex flex-col gap-1 border-b pb-3 text-xs last:border-b-0"
                  >
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">v{v.version}</span>
                      {v.version === current ? (
                        <Badge>{t("capabilities:versions.current")}</Badge>
                      ) : null}
                      {kind === "skill" && v.scan_status ? (
                        <Badge variant={SCAN_BADGE_VARIANT[v.scan_status]}>
                          {t(`capabilities:scan.status.${v.scan_status}`)}
                          {v.scan_report && v.scan_report.findings.length > 0
                            ? ` (${v.scan_report.findings.length})`
                            : ""}
                        </Badge>
                      ) : null}
                      {kind === "plugin" && !v.approved ? (
                        <button
                          type="button"
                          className="ml-auto text-primary hover:underline"
                          onClick={() => onReview?.(v as never)}
                        >
                          {t("capabilities:versions.review")}
                        </button>
                      ) : null}
                    </div>
                    <span className="font-mono break-all text-muted-foreground">
                      sha256:{v.sha256}
                    </span>
                    <span className="text-muted-foreground">
                      {v.source.type === "git"
                        ? `${v.source.url}${v.source.path ? ` / ${v.source.path}` : ""} @ ${(v.git_commit || v.source.ref || "").slice(0, 12)}`
                        : t("capabilities:versions.uploaded")}{" "}
                      / {formatBytes(v.size_bytes)} / {formatDateTime(v.created_at)}
                    </span>
                    {kind === "skill" && v.scan_report && v.scan_report.findings.length > 0 ? (
                      <div className="mt-1.5 flex flex-col gap-1 rounded-md border bg-muted/30 p-2">
                        <button
                          type="button"
                          aria-expanded={findingsExpanded}
                          className="flex w-full items-center gap-1.5 text-left text-xs font-medium"
                          onClick={() =>
                            setExpandedFindings((prev) => ({
                              ...prev,
                              [v.id]: !findingsExpanded,
                            }))
                          }
                        >
                          {findingsExpanded ? (
                            <ChevronDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
                          ) : (
                            <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground" />
                          )}
                          <span>
                            {t("capabilities:scan.findingsHeading", {
                              count: v.scan_report.findings.length,
                              score: v.scan_report.score,
                            })}
                          </span>
                        </button>
                        {findingsExpanded ? (
                          <ul className="flex flex-col gap-1">
                            {v.scan_report.findings.map((f) => (
                              <li
                                key={`${f.rule_id}:${f.path}:${f.line ?? 0}:${f.message}`}
                                className="flex flex-col gap-0.5 text-xs"
                              >
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <Badge
                                    variant={
                                      f.severity === "critical" || f.severity === "high"
                                        ? "destructive"
                                        : "outline"
                                    }
                                    className="px-1 py-0 text-xs"
                                  >
                                    {t(`capabilities:scan.severity.${f.severity}`)}
                                  </Badge>
                                  <span className="font-mono text-muted-foreground">
                                    {f.path}
                                    {f.line ? `:${f.line}` : ""}
                                  </span>
                                  <span className="font-mono text-xs text-muted-foreground">
                                    {f.rule_id}
                                  </span>
                                </div>
                                <span>{f.message}</span>
                              </li>
                            ))}
                          </ul>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                );
              })}
              {hasMore ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="self-start"
                  onClick={() =>
                    setBatchState({ key: scopeKey, count: visibleCount + VERSIONS_BATCH_SIZE })
                  }
                >
                  {t("common:actions.showMore")}
                </Button>
              ) : null}
            </div>
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
