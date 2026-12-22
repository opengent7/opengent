import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel, FieldLegend, FieldSet } from "~/components/ui/field";
import { useCan } from "~/features/access/useCan";
import { tenantProvidersQuery } from "~/features/agents/api";

export const AGENT_KINDS = [
  "claude-code",
  "codex",
  "opencode",
  "pi",
  "antigravity",
  "qwen-code",
  "cursor",
] as const;
export type AgentKind = (typeof AGENT_KINDS)[number];

type TenantProvider = components["schemas"]["TenantProvider"];

const MCP_SYNCED_AGENTS: ReadonlySet<AgentKind> = new Set(AGENT_KINDS);
const SUBAGENT_SYNCED_AGENTS: ReadonlySet<AgentKind> = new Set([
  "claude-code",
  "codex",
  "cursor",
  "opencode",
  "antigravity",
  "qwen-code",
]);
const AGENT_KIND_SET: ReadonlySet<string> = new Set(AGENT_KINDS);

const DRIVER_TO_AGENT_KIND: Partial<Record<TenantProvider["driver"], AgentKind>> = {
  claudeAgent: "claude-code",
  codex: "codex",
  opencode: "opencode",
  pi: "pi",
  antigravity: "antigravity",
  cursor: "cursor",
};

function providerToAgentKind(p: TenantProvider): AgentKind | null {
  if (p.agent_key && AGENT_KIND_SET.has(p.agent_key)) {
    return p.agent_key as AgentKind;
  }
  if (p.acp_key && AGENT_KIND_SET.has(p.acp_key)) {
    return p.acp_key as AgentKind;
  }
  return DRIVER_TO_AGENT_KIND[p.driver] ?? null;
}

type AgentOption = {
  kind: AgentKind;
  label: string;
  enabled: boolean;
  synced: boolean;
};

type AgentPickerProps = {
  tenant?: string;
  capability?: "skill" | "mcp" | "instruction" | "subagent";
  value: AgentKind[];
  onChange: (value: AgentKind[]) => void;
  idPrefix: string;
};

export function AgentPicker({
  tenant,
  capability = "skill",
  value,
  onChange,
  idPrefix,
}: AgentPickerProps) {
  const { t } = useTranslation("capabilities");
  const canViewAgents = useCan("agents.view");
  const [showDisabled, setShowDisabled] = useState(false);

  const providersQuery = useQuery({
    ...tenantProvidersQuery(tenant ?? ""),
    enabled: Boolean(tenant) && canViewAgents,
    retry: false,
  });
  const providerItems = providersQuery.data?.items as TenantProvider[] | undefined;

  const isSynced = (kind: AgentKind) => {
    if (capability === "mcp") return MCP_SYNCED_AGENTS.has(kind);
    if (capability === "subagent") return SUBAGENT_SYNCED_AGENTS.has(kind);
    return true;
  };

  const toggle = (kind: AgentKind, checked: boolean) => {
    if (checked) {
      if (!value.includes(kind)) onChange([...value, kind]);
    } else {
      onChange(value.filter((x) => x !== kind));
    }
  };

  let primaryOptions: AgentOption[];
  let disabledOptions: AgentOption[] = [];
  const unsupportedEnabledNames: string[] = [];
  const syncedWithPolicy = Boolean(providerItems && providerItems.length > 0);

  if (syncedWithPolicy && providerItems) {
    const seen = new Set<AgentKind>();
    const allOptions: AgentOption[] = [];
    for (const item of providerItems) {
      const kind = providerToAgentKind(item);
      if (kind) {
        if (seen.has(kind)) continue;
        seen.add(kind);
        allOptions.push({
          kind,
          label: item.display_name || t(`agents.${kind}`),
          enabled: item.enabled,
          synced: isSynced(kind),
        });
      } else if (item.enabled) {
        unsupportedEnabledNames.push(item.display_name || item.driver);
      }
    }
    for (const kind of AGENT_KINDS) {
      if (!seen.has(kind)) {
        seen.add(kind);
        allOptions.push({
          kind,
          label: t(`agents.${kind}`),
          enabled: false,
          synced: isSynced(kind),
        });
      }
    }
    for (const kind of value) {
      if (!seen.has(kind)) {
        seen.add(kind);
        allOptions.push({
          kind,
          label: t(`agents.${kind}`),
          enabled: false,
          synced: isSynced(kind),
        });
      }
    }
    primaryOptions = allOptions.filter((o) => o.enabled || value.includes(o.kind));
    disabledOptions = allOptions.filter((o) => !o.enabled && !value.includes(o.kind));
  } else {
    primaryOptions = AGENT_KINDS.map((kind) => ({
      kind,
      label: t(`agents.${kind}`),
      enabled: true,
      synced: isSynced(kind),
    }));
  }

  const renderOption = (opt: AgentOption) => (
    <Field key={opt.kind} orientation="horizontal" className="w-auto gap-2">
      <Checkbox
        id={`${idPrefix}-${opt.kind}`}
        checked={value.includes(opt.kind)}
        onCheckedChange={(c) => toggle(opt.kind, Boolean(c))}
      />
      <FieldLabel htmlFor={`${idPrefix}-${opt.kind}`} className="font-normal">
        {opt.label}
      </FieldLabel>
      {syncedWithPolicy && !opt.enabled ? (
        <Badge variant="outline" className="px-1.5 py-0 text-xs font-normal text-muted-foreground">
          {t("agentPicker.disabledBadge")}
        </Badge>
      ) : null}
      {!opt.synced ? (
        <Badge
          variant="secondary"
          className="px-1.5 py-0 text-xs font-normal text-muted-foreground"
        >
          {t(
            capability === "subagent"
              ? "agentPicker.subagentPendingBadge"
              : "agentPicker.mcpPendingBadge",
          )}
        </Badge>
      ) : null}
    </Field>
  );

  const hasUnsyncedVisible =
    (capability === "mcp" || capability === "subagent") &&
    (primaryOptions.some((o) => !o.synced) ||
      ((showDisabled || primaryOptions.length === 0) && disabledOptions.some((o) => !o.synced)));

  return (
    <FieldSet>
      <FieldLegend variant="label">{t("fields.agents")}</FieldLegend>
      {primaryOptions.length > 0 ? (
        <div className="flex flex-wrap gap-x-4 gap-y-2.5">{primaryOptions.map(renderOption)}</div>
      ) : (
        <p className="text-xs text-muted-foreground">{t("agentPicker.noneEnabled")}</p>
      )}
      {disabledOptions.length > 0 ? (
        <div className="flex flex-col gap-2">
          {primaryOptions.length > 0 ? (
            <button
              type="button"
              className="inline-flex w-fit items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
              aria-expanded={showDisabled}
              onClick={() => setShowDisabled((prev) => !prev)}
            >
              {showDisabled ? (
                <>
                  <ChevronDownIcon className="size-3.5" />
                  {t("agentPicker.hideDisabled")}
                </>
              ) : (
                <>
                  <ChevronRightIcon className="size-3.5" />
                  {t("agentPicker.showDisabled", { count: disabledOptions.length })}
                </>
              )}
            </button>
          ) : null}
          {showDisabled || primaryOptions.length === 0 ? (
            <div className="flex flex-wrap gap-x-4 gap-y-2.5">
              {disabledOptions.map(renderOption)}
            </div>
          ) : null}
        </div>
      ) : null}
      <FieldDescription>
        {t("agentsHelp")}
        {syncedWithPolicy ? ` ${t("agentPicker.syncedWithPolicy")}` : ""}
        {hasUnsyncedVisible
          ? ` ${t(capability === "subagent" ? "agentPicker.subagentSyncNote" : "agentPicker.mcpSyncNote")}`
          : ""}
        {unsupportedEnabledNames.length > 0
          ? ` ${t("agentPicker.unsupportedEnabled", { agents: unsupportedEnabledNames.join("、") })}`
          : ""}
      </FieldDescription>
    </FieldSet>
  );
}
