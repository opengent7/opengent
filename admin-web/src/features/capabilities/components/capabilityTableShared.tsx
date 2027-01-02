import type { ColumnDef } from "@tanstack/react-table";
import { useTranslation } from "react-i18next";

import { SearchInput } from "~/components/SearchInput";
import { VendorLogo } from "~/components/VendorLogo";
import type { Mode } from "~/features/capabilities/components/ModeSelect";

export type CapabilityTableProps = { tenant: string; projectId?: string };

export const CAPABILITY_MODES: readonly Mode[] = ["default", "optional"];

export function getCapabilityId<T extends { id: string }>(item: T): string {
  return item.id;
}

export function agentsColumn<T extends { applicable_agents: string[] }>(
  t: (k: never, opts?: { defaultValue: string }) => string,
): ColumnDef<T> {
  const tr = (k: string, defaultValue?: string) =>
    defaultValue !== undefined ? t(k as never, { defaultValue }) : t(k as never);
  return {
    id: "agents",
    header: tr("capabilities:fields.agents"),
    meta: { label: tr("capabilities:fields.agents") },
    cell: ({ row }) =>
      row.original.applicable_agents.length === 0 ? (
        <span className="text-muted-foreground">{tr("capabilities:allAgents")}</span>
      ) : (
        <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground">
          {row.original.applicable_agents.map((a) => (
            <span key={a} className="inline-flex items-center gap-1 text-foreground">
              <VendorLogo vendor={a} className="text-muted-foreground" />
              <span>{tr(`capabilities:agents.${a}`, a)}</span>
            </span>
          ))}
        </div>
      ),
  };
}

export function nameCell(name: string, description: string) {
  return (
    <div className="flex flex-col">
      <span className="font-mono font-medium">{name}</span>
      {description ? <span className="text-muted-foreground">{description}</span> : null}
    </div>
  );
}

export function CapabilitySearchInput({
  value,
  onChange,
  onClear,
}: {
  value: string;
  onChange: (next: string) => void;
  onClear: () => void;
}) {
  const { t } = useTranslation("capabilities");
  return (
    <SearchInput
      value={value}
      onChange={onChange}
      onClear={onClear}
      placeholder={t("searchPlaceholder")}
    />
  );
}

type IndexedEntry<T> = { item: T; haystack: string };

export function createCapabilitySearchFilter<T>(
  buildHaystack: (item: T) => string,
): (items: readonly T[] | undefined, needle: string) => T[] | undefined {
  const indexCache = new WeakMap<readonly T[], IndexedEntry<T>[]>();
  return (items, needle) => {
    if (!items) return undefined;
    if (!needle) return items as T[];
    let indexed = indexCache.get(items);
    if (!indexed) {
      indexed = items.map((item) => ({ item, haystack: buildHaystack(item).toLowerCase() }));
      indexCache.set(items, indexed);
    }
    const matched: T[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(needle)) matched.push(entry.item);
    }
    return matched;
  };
}

export function createScopedCapabilityList<T extends { scope: string; project_id?: string }>(): (
  items: readonly T[] | undefined,
  projectId?: string,
) => T[] | undefined {
  const scopeCache = new WeakMap<readonly T[], Map<string, T[]>>();
  return (items, projectId) => {
    if (!items) return undefined;
    const key = projectId ?? "";
    let byScope = scopeCache.get(items);
    if (!byScope) {
      byScope = new Map();
      scopeCache.set(items, byScope);
    }
    let scoped = byScope.get(key);
    if (!scoped) {
      scoped = items.filter((item) =>
        projectId
          ? item.scope === "project" && item.project_id === projectId
          : item.scope === "tenant",
      );
      byScope.set(key, scoped);
    }
    return scoped;
  };
}
