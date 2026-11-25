import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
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
type Version = {
  id: string;
  version: number;
  sha256: string;
  size_bytes: number;
  source: Source;
  git_commit: string;
  created_at: string;
  approved?: boolean;
};
type VersionsSheetProps = {
  tenant: string;
  kind: "skill" | "plugin";
  id: string;
  name: string;
  current: number;
  onClose: () => void;
  onReview?: (version: components["schemas"]["AgentPluginVersion"]) => void;
};

/** 版本历史与 SHA-256（需求文档 §10.2.17）。插件版本另外显示是否已审查发布，未发布的可以打开审查。 */
export function VersionsSheet({
  tenant,
  kind,
  id,
  name,
  current,
  onClose,
  onReview,
}: VersionsSheetProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation("capabilities");
  const query = useQuery({
    queryKey: capKeys.versions(tenant, kind, id),
    queryFn: () =>
      kind === "skill"
        ? api.skills.listVersions({ path: { skill: id } })
        : api.agentPlugins.listVersions({ path: { plugin: id } }),
  });
  return (
    <Sheet open onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="sm:max-w-lg">
        <SheetHeader>
          <SheetTitle>{t("versions.title", { name })}</SheetTitle>
          <SheetDescription>{t("versions.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex flex-col gap-3 overflow-y-auto px-4 pb-4">
          {query.isPending ? (
            <Skeleton className="h-32" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} />
          ) : query.data.items.length === 0 ? (
            <p className="text-xs text-muted-foreground">{t("versions.empty")}</p>
          ) : (
            (query.data.items as Version[]).map((v) => (
              <div key={v.id} className="flex flex-col gap-1 border-b pb-3 text-xs last:border-b-0">
                <div className="flex items-center gap-2">
                  <span className="font-medium">v{v.version}</span>
                  {v.version === current ? <Badge>{t("versions.current")}</Badge> : null}
                  {kind === "plugin" && !v.approved ? (
                    <button
                      type="button"
                      className="ml-auto text-primary hover:underline"
                      onClick={() => onReview?.(v as never)}
                    >
                      {t("versions.review")}
                    </button>
                  ) : null}
                </div>
                <span className="font-mono break-all text-muted-foreground">sha256:{v.sha256}</span>
                <span className="text-muted-foreground">
                  {v.source.type === "git"
                    ? `${v.source.url}${v.source.path ? ` · ${v.source.path}` : ""} @ ${(v.git_commit || v.source.ref || "").slice(0, 12)}`
                    : t("versions.uploaded")}{" "}
                  · {formatBytes(v.size_bytes)} · {formatDateTime(v.created_at)}
                </span>
              </div>
            ))
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
