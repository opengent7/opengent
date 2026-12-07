import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { formatBytes } from "~/lib/format";

type Artifact = components["schemas"]["AgentArtifact"];
type ArtifactListProps = { artifacts: Artifact[] | undefined };

const VARIANT: Record<Artifact["status"], "default" | "secondary" | "destructive" | "outline"> = {
  ready: "default",
  pending: "outline",
  fetching: "secondary",
  failed: "destructive",
};

export function ArtifactList({ artifacts }: ArtifactListProps) {
  const { t } = useTranslation("platform");
  if (!artifacts?.length) {
    return <span className="text-muted-foreground">{t("agents.artifacts.none")}</span>;
  }
  return (
    <div className="flex flex-col gap-1">
      {artifacts.map((a) => (
        <div key={a.platform} className="flex flex-col gap-0.5">
          <div className="flex items-center gap-1.5">
            <span className="font-mono text-xs">{a.platform}</span>
            <Badge variant={VARIANT[a.status]} title={a.sha256 ? `sha256 ${a.sha256}` : undefined}>
              {t(`agents.artifacts.statuses.${a.status}`)}
            </Badge>
            {a.status === "ready" ? (
              <span className="text-xs text-muted-foreground tabular-nums">
                {formatBytes(a.size_bytes)} · {a.sha256.slice(0, 12)} ·{" "}
                {t(`agents.artifacts.sources.${a.source}`)}
              </span>
            ) : null}
          </div>
          {a.status === "failed" && a.error ? (
            <span className="max-w-80 truncate text-xs text-muted-foreground" title={a.error}>
              {a.error}
            </span>
          ) : null}
        </div>
      ))}
    </div>
  );
}
