import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { type Mcp, parseDisabledTools } from "~/features/capabilities/components/mcpDialogTypes";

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
  const { t } = useTranslation(["capabilities"]);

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
            <div className="flex max-h-48 flex-col gap-1.5 overflow-y-auto pr-1">
              {discoveredTools.map((tool) => {
                const disabledSet = new Set(parseDisabledTools(disabledToolsText));
                const enabled = !disabledSet.has(tool.name);
                return (
                  <label
                    key={tool.name}
                    className="flex cursor-pointer items-start gap-2 rounded px-1.5 py-1 text-xs hover:bg-muted/60"
                  >
                    <Checkbox
                      className="mt-0.5 shrink-0"
                      checked={enabled}
                      onCheckedChange={(checked) => {
                        const next = new Set(parseDisabledTools(disabledToolsText));
                        if (checked) next.delete(tool.name);
                        else next.add(tool.name);
                        onDisabledToolsTextChange([...next].join("\n"));
                      }}
                    />
                    <span className="flex min-w-0 flex-col">
                      <span className="font-mono font-medium text-foreground">{tool.name}</span>
                      {tool.description ? (
                        <span className="line-clamp-2 text-muted-foreground">
                          {tool.description}
                        </span>
                      ) : null}
                    </span>
                  </label>
                );
              })}
            </div>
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
