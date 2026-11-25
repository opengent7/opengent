import { DownloadIcon } from "lucide-react";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Label } from "~/components/ui/label";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { type LogPhase, useBuildLog } from "~/features/custom-images/useBuildLog";

type BuildLogViewerProps = {
  tenant: string;
  buildId: string;
  /** 日志读完且构建已结束（收到 end）时回调，页面据此立即刷新构建状态。 */
  onEnded?: () => void;
};

const PHASE_VARIANT: Record<LogPhase, "outline" | "secondary" | "destructive"> = {
  loading: "outline",
  live: "secondary",
  reconnecting: "outline",
  ended: "outline",
  error: "destructive",
};

/**
 * 构建日志查看器：等宽字体，实时跟随时自动滚动到底部（可关闭），连接状态可见；构建结束后可以下载全文。
 * 日志是租户数据（构建命令输出），只对能管理该镜像的角色可见，读取写审计（plan-custom-images.md 4.6）。
 */
export function BuildLogViewer({ tenant, buildId, onEnded }: BuildLogViewerProps) {
  const { t } = useTranslation("customImages");
  const log = useBuildLog(tenant, buildId);
  const [autoScroll, setAutoScroll] = useState(true);
  const viewport = useRef<HTMLPreElement>(null);
  const text = log.chunks.map((c) => c.text).join("");

  const ended = log.phase === "ended";
  const notifyEnded = useEffectEvent(() => onEnded?.());
  useEffect(() => {
    if (ended) notifyEnded();
  }, [ended]);

  // 新日志到达时滚动到底部（自动滚动开启时）。
  useEffect(() => {
    const el = viewport.current;
    if (!autoScroll || !el || text === "") return;
    el.scrollTop = el.scrollHeight;
  }, [text, autoScroll]);

  const download = () => {
    const url = URL.createObjectURL(new Blob([text], { type: "text/plain;charset=utf-8" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${buildId}.log`;
    a.click();
    URL.revokeObjectURL(url);
  };

  return (
    <Card className="flex-1">
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          {t("logs.title")}
          <Badge variant={PHASE_VARIANT[log.phase]} aria-live="polite">
            {log.phase === "loading" || log.phase === "reconnecting" ? (
              <Spinner data-icon="inline-start" />
            ) : null}
            {t(`logs.phase.${log.phase}`)}
          </Badge>
        </CardTitle>
        <CardDescription>{t("logs.description")}</CardDescription>
        <CardAction className="flex items-center gap-3">
          <div className="flex items-center gap-2">
            <Switch
              id="build-log-autoscroll"
              checked={autoScroll}
              onCheckedChange={setAutoScroll}
            />
            <Label htmlFor="build-log-autoscroll">{t("logs.autoScroll")}</Label>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={log.phase !== "ended" || text === ""}
            onClick={download}
          >
            <DownloadIcon data-icon="inline-start" />
            {t("logs.download")}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-1 flex-col gap-3">
        {log.phase === "error" ? (
          <ErrorAlert error={log.error} message={imageErrorMessage(log.error, "logs")} />
        ) : null}
        {log.phase === "loading" && log.chunks.length === 0 ? (
          <Skeleton className="h-64" />
        ) : (
          <pre
            ref={viewport}
            role="log"
            aria-label={t("logs.title")}
            tabIndex={0}
            className="h-[28rem] overflow-auto xl:h-auto xl:min-h-[28rem] xl:flex-1 xl:basis-0 rounded-md bg-muted p-3 font-mono text-xs/relaxed break-all whitespace-pre-wrap"
          >
            {text || <span className="text-muted-foreground">{t("logs.empty")}</span>}
          </pre>
        )}
        {log.truncated ? (
          <p className="text-xs text-muted-foreground">{t("logs.truncated")}</p>
        ) : null}
      </CardContent>
    </Card>
  );
}
