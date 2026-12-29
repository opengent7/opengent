import type { components } from "@opengent/sdk";
import { useDeferredValue, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { type Mcp, parseDisabledTools } from "~/features/capabilities/components/mcpDialogTypes";
import { computeVirtualWindow } from "~/lib/virtualWindow";

const TOOL_VIRTUAL_THRESHOLD = 40;
const TOOL_VIEWPORT_HEIGHT = 192;
const TOOL_ROW_HEIGHT = 48;
const TOOL_OVERSCAN = 6;
const TOOL_FILTER_THRESHOLD = 8;

async function runDiscoverMcpTools(args: {
  tenant: string;
  mcpServerId: string;
  t: ReturnType<typeof useTranslation<["capabilities"]>>["t"];
  onDiscoveringToolsChange: (v: boolean) => void;
  onDiscoveredToolsChange: (v: components["schemas"]["McpServerTool"][] | null) => void;
  onDiscoveredTruncatedChange: (v: boolean) => void;
  onError: (err: unknown) => void;
}): Promise<void> {
  args.onDiscoveringToolsChange(true);
  try {
    const res = await api.mcpServers.test({
      path: { mcp_server: args.mcpServerId },
      headers: { "X-OpenGent-Tenant": args.tenant },
    });
    if (!res.ok) {
      const reason = res.error_class
        ? args.t(`capabilities:mcp.errorClasses.${res.error_class}`, {
            defaultValue: res.error_class,
          })
        : args.t("capabilities:mcp.errorClasses.internal");
      toast.add({
        type: "error",
        title: args.t("capabilities:mcp.disabledTools.discoverFailed", {
          reason: res.status_code ? `${reason} (HTTP ${res.status_code})` : reason,
        }),
      });
      return;
    }
    args.onDiscoveredToolsChange(res.tools ?? []);
    args.onDiscoveredTruncatedChange(Boolean(res.tools_truncated));
  } catch (err) {
    args.onError(err);
  } finally {
    args.onDiscoveringToolsChange(false);
  }
}

function DiscoveredToolsList({
  tools,
  disabledSet,
  filterKey,
  onToggle,
}: {
  tools: readonly components["schemas"]["McpServerTool"][];
  disabledSet: ReadonlySet<string>;
  filterKey: string;
  onToggle: (name: string, checked: boolean) => void;
}) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const [scrollMetrics, setScrollMetrics] = useState({
    filterKey: "",
    scrollTop: 0,
    viewportHeight: TOOL_VIEWPORT_HEIGHT,
  });
  const totalCount = tools.length;
  const isVirtualized = totalCount > TOOL_VIRTUAL_THRESHOLD;

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    scroller.scrollTop = 0;
    if (!isVirtualized) return;
    let rafId: number | null = null;
    let lastStart = -1;
    let lastEnd = -1;
    const sync = () => {
      const viewportHeight = scroller.clientHeight || TOOL_VIEWPORT_HEIGHT;
      const maxScrollTop = Math.max(0, totalCount * TOOL_ROW_HEIGHT - viewportHeight);
      if (scroller.scrollTop > maxScrollTop) {
        scroller.scrollTop = maxScrollTop;
      }
      const next = computeVirtualWindow(
        scroller.scrollTop,
        viewportHeight,
        totalCount,
        TOOL_ROW_HEIGHT,
        TOOL_OVERSCAN,
      );
      if (next.startIndex !== lastStart || next.endIndex !== lastEnd) {
        lastStart = next.startIndex;
        lastEnd = next.endIndex;
        setScrollMetrics({
          filterKey,
          scrollTop: scroller.scrollTop,
          viewportHeight,
        });
      }
    };
    const onScroll = () => {
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        sync();
      });
    };
    sync();
    scroller.addEventListener("scroll", onScroll, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(sync) : null;
    observer?.observe(scroller);
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", onScroll);
      observer?.disconnect();
    };
  }, [isVirtualized, totalCount, filterKey]);

  const effectiveScrollTop = scrollMetrics.filterKey === filterKey ? scrollMetrics.scrollTop : 0;
  const virtualWindow = isVirtualized
    ? computeVirtualWindow(
        effectiveScrollTop,
        scrollMetrics.viewportHeight,
        totalCount,
        TOOL_ROW_HEIGHT,
        TOOL_OVERSCAN,
      )
    : null;
  const visibleTools = virtualWindow
    ? tools.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : tools;

  return (
    <div ref={scrollerRef} className="max-h-48 overflow-y-auto pr-1">
      {virtualWindow && virtualWindow.topSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: virtualWindow.topSpacer }} />
      ) : null}
      <div className="flex flex-col gap-1.5">
        {visibleTools.map((tool) => {
          const enabled = !disabledSet.has(tool.name);
          return (
            <label
              key={tool.name}
              className="flex cursor-pointer items-start gap-2 rounded px-1.5 py-1 text-xs hover:bg-muted/60"
            >
              <Checkbox
                className="mt-0.5 shrink-0"
                checked={enabled}
                onCheckedChange={(checked) => onToggle(tool.name, Boolean(checked))}
              />
              <span className="flex min-w-0 flex-col">
                <span className="font-mono font-medium text-foreground">{tool.name}</span>
                {tool.description ? (
                  <span className="line-clamp-2 text-muted-foreground">{tool.description}</span>
                ) : null}
              </span>
            </label>
          );
        })}
      </div>
      {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: virtualWindow.bottomSpacer }} />
      ) : null}
    </div>
  );
}

export function McpDisabledToolsField({
  tenant,
  initial,
  disabledToolsText,
  onDisabledToolsTextChange,
  discoveringTools,
  onDiscoveringToolsChange,
  discoveredTools,
  onDiscoveredToolsChange,
  discoveredTruncated,
  onDiscoveredTruncatedChange,
  onError,
}: {
  tenant: string;
  initial: Mcp | null;
  disabledToolsText: string;
  onDisabledToolsTextChange: (v: string) => void;
  discoveringTools: boolean;
  onDiscoveringToolsChange: (v: boolean) => void;
  discoveredTools: components["schemas"]["McpServerTool"][] | null;
  onDiscoveredToolsChange: (v: components["schemas"]["McpServerTool"][] | null) => void;
  discoveredTruncated: boolean;
  onDiscoveredTruncatedChange: (v: boolean) => void;
  onError: (err: unknown) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [toolFilter, setToolFilter] = useState("");
  const deferredToolFilter = useDeferredValue(toolFilter);

  const disabledSet = new Set(parseDisabledTools(disabledToolsText));
  const filterTerm = deferredToolFilter.trim().toLowerCase();
  const filteredTools =
    discoveredTools && filterTerm
      ? discoveredTools.filter(
          (tool) =>
            tool.name.toLowerCase().includes(filterTerm) ||
            (tool.description?.toLowerCase().includes(filterTerm) ?? false),
        )
      : (discoveredTools ?? []);

  const handleToggleTool = (name: string, checked: boolean) => {
    const next = new Set(disabledSet);
    if (checked) next.delete(name);
    else next.add(name);
    onDisabledToolsTextChange([...next].join("\n"));
  };

  return (
    <Field>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <FieldLabel htmlFor="mcp-disabled-tools">
          {t("capabilities:mcp.disabledTools.label")}
        </FieldLabel>
        {initial && initial.kind === "remote" ? (
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={discoveringTools}
            onClick={() =>
              void runDiscoverMcpTools({
                tenant,
                mcpServerId: initial.id,
                t,
                onDiscoveringToolsChange,
                onDiscoveredToolsChange,
                onDiscoveredTruncatedChange,
                onError,
              })
            }
          >
            {discoveringTools ? <Spinner data-icon="inline-start" /> : null}
            {t(
              discoveringTools
                ? "capabilities:mcp.disabledTools.discovering"
                : "capabilities:mcp.disabledTools.discoverAction",
            )}
          </Button>
        ) : null}
      </div>
      {discoveredTools ? (
        discoveredTools.length === 0 ? (
          <p className="text-xs text-muted-foreground">
            {t("capabilities:mcp.disabledTools.discoveredEmpty")}
          </p>
        ) : (
          <div className="flex flex-col gap-2 rounded-md border bg-muted/20 p-3">
            <p className="text-xs font-medium text-muted-foreground">
              {t("capabilities:mcp.disabledTools.discoveredSummary", {
                count: discoveredTools.length,
              })}
            </p>
            {discoveredTruncated ? (
              <p className="text-xs text-muted-foreground">
                {t("capabilities:mcp.disabledTools.discoveredTruncated")}
              </p>
            ) : null}
            {discoveredTools.length > TOOL_FILTER_THRESHOLD ? (
              <Input
                className="h-7 text-xs"
                placeholder={t("common:search.placeholderGeneric")}
                aria-label={t("common:search.placeholderGeneric")}
                value={toolFilter}
                onChange={(e) => setToolFilter(e.target.value)}
              />
            ) : null}
            {filteredTools.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("common:table.noMatch")}</p>
            ) : (
              <DiscoveredToolsList
                tools={filteredTools}
                disabledSet={disabledSet}
                filterKey={filterTerm}
                onToggle={handleToggleTool}
              />
            )}
          </div>
        )
      ) : null}
      <Textarea
        id="mcp-disabled-tools"
        rows={2}
        className="font-mono text-xs"
        placeholder={t("capabilities:mcp.disabledTools.placeholder")}
        value={disabledToolsText}
        onChange={(e) => onDisabledToolsTextChange(e.target.value)}
      />
      <FieldDescription>{t("capabilities:mcp.disabledTools.help")}</FieldDescription>
    </Field>
  );
}
