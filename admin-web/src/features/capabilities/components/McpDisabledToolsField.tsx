import type { components } from "@opengent/sdk";
import { type KeyboardEvent, useDeferredValue, useEffect, useId, useRef, useState } from "react";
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

type McpServerTool = components["schemas"]["McpServerTool"];
type IndexedTool = { tool: McpServerTool; haystack: string };

const toolIndexCache = new WeakMap<readonly McpServerTool[], IndexedTool[]>();

function getIndexedTools(tools: readonly McpServerTool[]): IndexedTool[] {
  const cached = toolIndexCache.get(tools);
  if (cached) return cached;
  const indexed = tools.map((tool) => ({
    tool,
    haystack: tool.description
      ? `${tool.name} ${tool.description}`.toLowerCase()
      : tool.name.toLowerCase(),
  }));
  toolIndexCache.set(tools, indexed);
  return indexed;
}

function resolveVirtualScroll(
  scrollTop: number,
  clientHeight: number,
  scrollHeight: number,
  totalCount: number,
  rowHeight: number,
  defaultViewportHeight: number,
): { clampedDomScrollTop: number | null; logicalScrollTop: number; viewportHeight: number } {
  const viewportHeight = clientHeight > 0 ? clientHeight : defaultViewportHeight;
  const maxLogicalScroll = Math.max(0, totalCount * rowHeight - viewportHeight);
  const safeScrollTop = Math.max(0, scrollTop);

  if (scrollHeight > viewportHeight) {
    const maxDomScroll = scrollHeight - viewportHeight;
    const clampedDomScrollTop = safeScrollTop > maxDomScroll ? maxDomScroll : null;
    const effectiveDomScrollTop = Math.min(safeScrollTop, maxDomScroll);
    const logicalScrollTop =
      maxDomScroll > 0 ? (effectiveDomScrollTop / maxDomScroll) * maxLogicalScroll : 0;
    return { clampedDomScrollTop, logicalScrollTop, viewportHeight };
  }

  return {
    clampedDomScrollTop: null,
    logicalScrollTop: Math.min(safeScrollTop, maxLogicalScroll),
    viewportHeight,
  };
}

function logicalToDomScrollTop(
  logicalScrollTop: number,
  viewportHeight: number,
  scrollHeight: number,
  maxLogicalScroll: number,
): number {
  if (scrollHeight > viewportHeight && maxLogicalScroll > 0) {
    const maxDomScroll = scrollHeight - viewportHeight;
    return (logicalScrollTop / maxLogicalScroll) * maxDomScroll;
  }
  return logicalScrollTop;
}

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
  listLabelledBy,
  onToggle,
}: {
  tools: readonly components["schemas"]["McpServerTool"][];
  disabledSet: ReadonlySet<string>;
  filterKey: string;
  listLabelledBy: string;
  onToggle: (name: string, checked: boolean) => void;
}) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const pendingFocusIndexRef = useRef<number | null>(null);
  const [scrollMetrics, setScrollMetrics] = useState({
    scopeKey: "",
    scrollTop: 0,
    viewportHeight: TOOL_VIEWPORT_HEIGHT,
  });
  const totalCount = tools.length;
  const scopeKey = `${filterKey}\0${totalCount}`;
  const isVirtualized = totalCount > TOOL_VIRTUAL_THRESHOLD;

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    scroller.scrollTop = 0;
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    pendingFocusIndexRef.current = null;
    if (!isVirtualized) return;
    let rafId: number | null = null;
    const sync = () => {
      const { clampedDomScrollTop, logicalScrollTop, viewportHeight } = resolveVirtualScroll(
        scroller.scrollTop,
        scroller.clientHeight,
        scroller.scrollHeight,
        totalCount,
        TOOL_ROW_HEIGHT,
        TOOL_VIEWPORT_HEIGHT,
      );
      if (clampedDomScrollTop !== null) {
        scroller.scrollTop = clampedDomScrollTop;
      }
      const next = computeVirtualWindow(
        logicalScrollTop,
        viewportHeight,
        totalCount,
        TOOL_ROW_HEIGHT,
        TOOL_OVERSCAN,
      );
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        setScrollMetrics({
          scopeKey,
          scrollTop: logicalScrollTop,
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
  }, [isVirtualized, totalCount, scopeKey]);

  const effectiveScrollTop = scrollMetrics.scopeKey === scopeKey ? scrollMetrics.scrollTop : 0;
  const virtualWindow = isVirtualized
    ? computeVirtualWindow(
        effectiveScrollTop,
        scrollMetrics.viewportHeight,
        totalCount,
        TOOL_ROW_HEIGHT,
        TOOL_OVERSCAN,
      )
    : null;
  const startIndex = virtualWindow?.startIndex ?? 0;
  const endIndex = virtualWindow?.endIndex ?? totalCount;
  const visibleTools = virtualWindow ? tools.slice(startIndex, endIndex) : tools;

  useEffect(() => {
    const targetIndex = pendingFocusIndexRef.current;
    if (targetIndex === null || targetIndex < startIndex || targetIndex >= endIndex) return;
    const scroller = scrollerRef.current;
    const target = scroller?.querySelector<HTMLElement>(
      `[data-virtual-index="${targetIndex}"] [role="checkbox"]`,
    );
    if (!target) return;
    pendingFocusIndexRef.current = null;
    target.focus();
    if (typeof target.scrollIntoView === "function") {
      target.scrollIntoView({ block: "nearest" });
    }
  }, [startIndex, endIndex]);

  const handleItemKeyDown = (event: KeyboardEvent<HTMLElement>, itemIndex: number) => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    const scroller = scrollerRef.current;
    const viewportHeight = scroller?.clientHeight || scrollMetrics.viewportHeight;
    const pageStep = Math.max(1, Math.floor(viewportHeight / TOOL_ROW_HEIGHT));
    let nextIndex: number | null = null;
    switch (event.key) {
      case "ArrowDown":
        nextIndex = Math.min(totalCount - 1, itemIndex + 1);
        break;
      case "ArrowUp":
        nextIndex = Math.max(0, itemIndex - 1);
        break;
      case "PageDown":
        nextIndex = Math.min(totalCount - 1, itemIndex + pageStep);
        break;
      case "PageUp":
        nextIndex = Math.max(0, itemIndex - pageStep);
        break;
      case "Home":
        nextIndex = 0;
        break;
      case "End":
        nextIndex = totalCount - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    if (nextIndex === itemIndex || !scroller) return;

    if (isVirtualized) {
      const maxLogicalScroll = Math.max(0, totalCount * TOOL_ROW_HEIGHT - viewportHeight);
      const itemTop = nextIndex * TOOL_ROW_HEIGHT;
      const itemBottom = itemTop + TOOL_ROW_HEIGHT;
      let targetLogicalScroll = effectiveScrollTop;
      if (nextIndex === 0) {
        targetLogicalScroll = 0;
      } else if (nextIndex === totalCount - 1) {
        targetLogicalScroll = maxLogicalScroll;
      } else if (itemTop < effectiveScrollTop) {
        targetLogicalScroll = itemTop;
      } else if (itemBottom > effectiveScrollTop + viewportHeight) {
        targetLogicalScroll = Math.min(maxLogicalScroll, itemBottom - viewportHeight);
      }

      if (
        targetLogicalScroll !== effectiveScrollTop ||
        viewportHeight !== scrollMetrics.viewportHeight ||
        scrollMetrics.scopeKey !== scopeKey
      ) {
        scroller.scrollTop = logicalToDomScrollTop(
          targetLogicalScroll,
          viewportHeight,
          scroller.scrollHeight,
          maxLogicalScroll,
        );
        const nextWindow = computeVirtualWindow(
          targetLogicalScroll,
          viewportHeight,
          totalCount,
          TOOL_ROW_HEIGHT,
          TOOL_OVERSCAN,
        );
        lastWindowRef.current = {
          startIndex: nextWindow.startIndex,
          endIndex: nextWindow.endIndex,
        };
        setScrollMetrics({
          scopeKey,
          scrollTop: targetLogicalScroll,
          viewportHeight,
        });
      }
    }

    const existing = scroller.querySelector<HTMLElement>(
      `[data-virtual-index="${nextIndex}"] [role="checkbox"]`,
    );
    if (existing) {
      pendingFocusIndexRef.current = null;
      existing.focus();
      if (typeof existing.scrollIntoView === "function") {
        existing.scrollIntoView({ block: "nearest" });
      }
    } else {
      pendingFocusIndexRef.current = nextIndex;
    }
  };

  return (
    <div ref={scrollerRef} className="max-h-48 overflow-y-auto pr-1">
      {virtualWindow && virtualWindow.topSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: virtualWindow.topSpacer }} />
      ) : null}
      <div role="list" aria-labelledby={listLabelledBy} className="flex flex-col gap-1.5">
        {visibleTools.map((tool, offset) => {
          const itemIndex = startIndex + offset;
          const enabled = !disabledSet.has(tool.name);
          return (
            <div
              key={tool.name}
              role="listitem"
              aria-setsize={totalCount}
              aria-posinset={itemIndex + 1}
              data-virtual-index={itemIndex}
            >
              <label className="flex cursor-pointer items-start gap-2 rounded px-1.5 py-1 text-xs hover:bg-muted/60">
                <Checkbox
                  className="mt-0.5 shrink-0"
                  checked={enabled}
                  onKeyDown={(e) => handleItemKeyDown(e, itemIndex)}
                  onCheckedChange={(checked) => onToggle(tool.name, Boolean(checked))}
                />
                <span className="flex min-w-0 flex-col">
                  <span className="font-mono font-medium text-foreground">{tool.name}</span>
                  {tool.description ? (
                    <span className="line-clamp-2 text-muted-foreground">{tool.description}</span>
                  ) : null}
                </span>
              </label>
            </div>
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
  const summaryId = useId();
  const [toolFilter, setToolFilter] = useState("");
  const deferredToolFilter = useDeferredValue(toolFilter);

  const disabledSet = new Set(parseDisabledTools(disabledToolsText));
  const filterTerm = deferredToolFilter.trim().toLowerCase();
  let filteredTools: readonly McpServerTool[];
  if (!discoveredTools) {
    filteredTools = [];
  } else if (!filterTerm) {
    filteredTools = discoveredTools;
  } else {
    const indexed = getIndexedTools(discoveredTools);
    const matched: McpServerTool[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(filterTerm)) matched.push(entry.tool);
    }
    filteredTools = matched;
  }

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
            <p id={summaryId} className="text-xs font-medium text-muted-foreground">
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
                listLabelledBy={summaryId}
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
