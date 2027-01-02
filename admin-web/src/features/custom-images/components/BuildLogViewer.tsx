import { DownloadIcon } from "~/components/icons";
import { memo, useEffect, useEffectEvent, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Label } from "~/components/ui/label";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { imageErrorMessage } from "~/features/custom-images/errors";
import {
  buildLineOffsets,
  DEFAULT_CHARS_PER_ROW,
  DEFAULT_LINE_HEIGHT,
  DEFAULT_VIEWPORT_HEIGHT,
  sliceLogWindow,
} from "~/features/custom-images/logBuffer";
import { type LogPhase, useBuildLog } from "~/features/custom-images/useBuildLog";
import { saveDownload } from "~/features/usage/download";

type BuildLogViewerProps = {
  tenant: string;
  buildId: string;
  paused?: boolean;
  onEnded?: () => void;
};

type ViewportMetrics = {
  viewportHeight: number;
  lineHeight: number;
  charsPerRow: number;
};

type ScrollOverride = {
  atLines: readonly string[];
  scrollTop: number;
};

const DEFAULT_METRICS: ViewportMetrics = {
  viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
  lineHeight: DEFAULT_LINE_HEIGHT,
  charsPerRow: DEFAULT_CHARS_PER_ROW,
};

const BOTTOM_STICKY_PX = 24;

const PHASE_VARIANT: Record<LogPhase, "outline" | "secondary" | "destructive"> = {
  loading: "outline",
  live: "secondary",
  reconnecting: "outline",
  ended: "outline",
  error: "destructive",
};

function readViewportMetrics(el: HTMLElement): ViewportMetrics {
  const style = window.getComputedStyle(el);
  const fontSize = Number.parseFloat(style.fontSize) || 12;
  const lineHeight = Number.parseFloat(style.lineHeight) || fontSize * 1.625;
  const paddingX =
    (Number.parseFloat(style.paddingLeft) || 0) + (Number.parseFloat(style.paddingRight) || 0);
  const innerWidth = Math.max(0, el.clientWidth - paddingX);
  const viewportHeight = el.clientHeight > 0 ? el.clientHeight : DEFAULT_VIEWPORT_HEIGHT;
  const charsPerRow =
    innerWidth > 0
      ? Math.max(20, Math.floor(innerWidth / (fontSize * 0.62)))
      : DEFAULT_CHARS_PER_ROW;
  return { viewportHeight, lineHeight, charsPerRow };
}

export const BuildLogViewer = memo(function BuildLogViewer({
  tenant,
  buildId,
  paused = false,
  onEnded,
}: BuildLogViewerProps) {
  const { t } = useTranslation("customImages");
  const log = useBuildLog(tenant, buildId, { paused });
  const [autoScroll, setAutoScroll] = useState(true);
  const [metrics, setMetrics] = useState<ViewportMetrics>(DEFAULT_METRICS);
  const [scrollOverride, setScrollOverride] = useState<ScrollOverride | null>(null);
  const viewport = useRef<HTMLPreElement>(null);
  const scrollRaf = useRef<number | null>(null);
  const linesRef = useRef(log.lines);
  const autoScrollRef = useRef(autoScroll);
  const savedScrollTopRef = useRef<number | null>(null);
  const wasPausedRef = useRef(paused);

  const offsets = buildLineOffsets(
    log.lines,
    metrics.lineHeight,
    metrics.charsPerRow,
    log.chainKey,
  );
  const anchorBottom =
    scrollOverride === null || (autoScroll && scrollOverride.atLines !== log.lines);
  const win = sliceLogWindow(log.lines, offsets, {
    scrollTop: anchorBottom ? 0 : scrollOverride.scrollTop,
    anchorBottom,
    viewportHeight: metrics.viewportHeight,
    lineHeight: metrics.lineHeight,
  });

  useEffect(() => {
    linesRef.current = log.lines;
    autoScrollRef.current = autoScroll;
    savedScrollTopRef.current = scrollOverride?.scrollTop ?? null;
  }, [log.lines, autoScroll, scrollOverride]);

  const ended = log.phase === "ended";
  const notifyEnded = useEffectEvent(() => onEnded?.());
  useEffect(() => {
    if (ended) notifyEnded();
  }, [ended]);

  const showLog = !(log.phase === "loading" && log.chunks.length === 0);

  useEffect(() => {
    if (!showLog || typeof ResizeObserver === "undefined") return;
    const el = viewport.current;
    if (!el) return;
    const update = () => {
      if (el.clientWidth === 0 && el.clientHeight === 0) return;
      const next = readViewportMetrics(el);
      setMetrics((prev) =>
        prev.viewportHeight === next.viewportHeight &&
        prev.lineHeight === next.lineHeight &&
        prev.charsPerRow === next.charsPerRow
          ? prev
          : next,
      );
    };
    const observer = new ResizeObserver(update);
    observer.observe(el);
    return () => observer.disconnect();
  }, [showLog]);

  const lastSeq = log.chunks.at(-1)?.seq ?? -1;
  useEffect(() => {
    if (paused || !autoScroll || !log.hasText || lastSeq < 0) return;
    const rafId = requestAnimationFrame(() => {
      const el = viewport.current;
      if (!el) return;
      el.scrollTop = el.scrollHeight;
    });
    return () => cancelAnimationFrame(rafId);
  }, [paused, lastSeq, autoScroll, log.hasText]);

  useEffect(() => {
    const wasPaused = wasPausedRef.current;
    wasPausedRef.current = paused;
    if (!wasPaused || paused || !log.hasText) return;
    const rafId = requestAnimationFrame(() => {
      const el = viewport.current;
      if (!el) return;
      if (autoScrollRef.current && savedScrollTopRef.current === null) {
        el.scrollTop = el.scrollHeight;
      } else if (savedScrollTopRef.current !== null) {
        el.scrollTop = savedScrollTopRef.current;
      }
    });
    return () => cancelAnimationFrame(rafId);
  }, [paused, log.hasText]);

  useEffect(
    () => () => {
      if (scrollRaf.current !== null) {
        cancelAnimationFrame(scrollRaf.current);
        scrollRaf.current = null;
      }
    },
    [],
  );

  const handleScroll = () => {
    if (scrollRaf.current !== null) return;
    scrollRaf.current = requestAnimationFrame(() => {
      scrollRaf.current = null;
      const el = viewport.current;
      if (!el) return;
      const distanceFromBottom = el.scrollHeight - el.clientHeight - el.scrollTop;
      if (distanceFromBottom <= BOTTOM_STICKY_PX && autoScrollRef.current) {
        setScrollOverride((prev) => (prev === null ? prev : null));
        return;
      }
      const nextTop = el.scrollTop;
      const curLines = linesRef.current;
      setScrollOverride((prev) =>
        prev !== null && prev.scrollTop === nextTop && prev.atLines === curLines
          ? prev
          : { atLines: curLines, scrollTop: nextTop },
      );
    });
  };

  const handleAutoScrollChange = (checked: boolean) => {
    setAutoScroll(checked);
    if (checked) {
      setScrollOverride(null);
      return;
    }
    const el = viewport.current;
    const currentTop =
      win.virtualized && anchorBottom
        ? Math.max(0, win.totalHeight - metrics.viewportHeight)
        : (el?.scrollTop ?? scrollOverride?.scrollTop ?? 0);
    setScrollOverride({ atLines: log.lines, scrollTop: currentTop });
  };

  const download = () => {
    saveDownload(new Blob([...log.lines], { type: "text/plain;charset=utf-8" }), `${buildId}.log`);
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
        <CardAction className="flex items-center gap-3">
          <div className="flex items-center gap-2">
            <Switch
              id="build-log-autoscroll"
              checked={autoScroll}
              onCheckedChange={handleAutoScrollChange}
            />
            <Label htmlFor="build-log-autoscroll">{t("logs.autoScroll")}</Label>
          </div>
          <Button variant="outline" size="sm" disabled={!log.hasText} onClick={download}>
            <DownloadIcon data-icon="inline-start" />
            {t("logs.download")}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-1 flex-col gap-3">
        {log.phase === "error" ? (
          <ErrorAlert error={log.error} message={imageErrorMessage(log.error, "logs")} />
        ) : null}
        {!showLog ? (
          <Skeleton className="h-64" />
        ) : (
          <pre
            ref={viewport}
            role="log"
            aria-label={t("logs.title")}
            tabIndex={0}
            onScroll={handleScroll}
            className="h-[28rem] overflow-auto xl:h-auto xl:min-h-[28rem] xl:flex-1 xl:basis-0 rounded-md bg-muted p-3 font-mono text-xs/relaxed break-all whitespace-pre-wrap"
          >
            {!log.hasText ? (
              <span className="text-muted-foreground">{t("logs.empty")}</span>
            ) : win.virtualized ? (
              <>
                <div aria-hidden="true" style={{ height: win.topHeight }} />
                <div>{win.visibleText}</div>
                <div aria-hidden="true" style={{ height: win.bottomHeight }} />
              </>
            ) : (
              win.visibleText
            )}
          </pre>
        )}
        {log.truncated ? (
          <p className="text-xs text-muted-foreground">{t("logs.truncated")}</p>
        ) : null}
      </CardContent>
    </Card>
  );
});
