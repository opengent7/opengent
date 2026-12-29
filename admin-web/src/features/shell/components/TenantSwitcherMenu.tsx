import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { ShieldIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "~/components/ui/command";
import { Spinner } from "~/components/ui/spinner";
import { membershipHasAdminAccess } from "~/features/access/permissions";
import { useCurrentTenant, useIsPlatformArea, useMe } from "~/features/shell/context";
import { tenantSection } from "~/features/shell/nav";
import { platformTenantSearchQuery } from "~/features/tenants/api";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

export const MAX_VISIBLE_TENANTS = 60;

type TenantMembership = components["schemas"]["TenantMembership"];
type SearchableTenant = {
  id: string;
  name: string;
  slug: string;
};

export type IndexedTenant<T extends SearchableTenant = TenantMembership> = {
  item: T;
  nameLower: string;
  slugLower: string;
};

const indexedTenantCache = new WeakMap<
  readonly SearchableTenant[],
  IndexedTenant<SearchableTenant>[]
>();
const memberIdSetCache = new WeakMap<readonly SearchableTenant[], ReadonlySet<string>>();

export function indexSearchableTenants<T extends SearchableTenant>(
  tenants: readonly T[],
): IndexedTenant<T>[] {
  const cached = indexedTenantCache.get(tenants);
  if (cached && cached.length === tenants.length) {
    return cached as IndexedTenant<T>[];
  }
  const indexed = new Array<IndexedTenant<T>>(tenants.length);
  for (let i = 0; i < tenants.length; i++) {
    const item = tenants[i]!;
    indexed[i] = {
      item,
      nameLower: item.name.toLowerCase(),
      slugLower: item.slug.toLowerCase(),
    };
  }
  indexedTenantCache.set(tenants, indexed);
  return indexed;
}

function getMemberIdSet(tenants: readonly SearchableTenant[]): ReadonlySet<string> {
  const cached = memberIdSetCache.get(tenants);
  if (cached) return cached;
  const ids = new Set<string>();
  for (let i = 0; i < tenants.length; i++) {
    ids.add(tenants[i]!.id);
  }
  memberIdSetCache.set(tenants, ids);
  return ids;
}

function normalizeLimit(limit: number | undefined, fallback: number): number {
  if (limit === Number.POSITIVE_INFINITY) return Number.POSITIVE_INFINITY;
  if (limit === Number.NEGATIVE_INFINITY) return 0;
  if (typeof limit === "number" && Number.isFinite(limit)) {
    return Math.max(0, Math.floor(limit));
  }
  return fallback;
}

export function selectVisibleTenants<T extends SearchableTenant>(
  indexed: readonly IndexedTenant<T>[],
  needle: string,
  activeTenantId?: string,
  limit = MAX_VISIBLE_TENANTS,
): { visible: T[]; total: number } {
  const cap = normalizeLimit(limit, MAX_VISIBLE_TENANTS);
  if (indexed.length === 0) return { visible: [], total: 0 };

  if (!needle) {
    const total = indexed.length;
    if (cap === 0) return { visible: [], total };
    const count = Math.min(cap, total);
    const visible = new Array<T>(count);
    let activeIncluded = false;
    for (let i = 0; i < count; i++) {
      const item = indexed[i]!.item;
      visible[i] = item;
      if (activeTenantId && item.id === activeTenantId) activeIncluded = true;
    }
    if (activeTenantId && !activeIncluded && total > count) {
      for (let i = count; i < total; i++) {
        const item = indexed[i]!.item;
        if (item.id === activeTenantId) {
          visible.pop();
          visible.unshift(item);
          break;
        }
      }
    }
    return { visible, total };
  }

  const exactSlug: T[] = [];
  const exactName: T[] = [];
  const partial: T[] = [];
  let activeItem: T | undefined;
  let total = 0;
  for (let i = 0; i < indexed.length; i++) {
    const { item, nameLower, slugLower } = indexed[i]!;
    const isExactSlug = slugLower === needle;
    const isExactName = !isExactSlug && nameLower === needle;
    if (
      !isExactSlug &&
      !isExactName &&
      !nameLower.includes(needle) &&
      !slugLower.includes(needle)
    ) {
      continue;
    }
    total++;
    if (activeTenantId && item.id === activeTenantId) {
      activeItem = item;
    }
    if (isExactSlug) {
      if (exactSlug.length < cap) {
        exactSlug.push(item);
      }
    } else if (isExactName) {
      if (exactName.length < cap) {
        exactName.push(item);
      }
    } else if (exactSlug.length + exactName.length + partial.length < cap) {
      partial.push(item);
    }
  }
  const visibleSlug = exactSlug;
  const remainingAfterSlug = cap - visibleSlug.length;
  const visibleName = exactName.slice(0, remainingAfterSlug);
  const remainingAfterName = remainingAfterSlug - visibleName.length;
  const visiblePartial = partial.slice(0, remainingAfterName);
  if (
    activeItem &&
    !visibleSlug.includes(activeItem) &&
    !visibleName.includes(activeItem) &&
    !visiblePartial.includes(activeItem)
  ) {
    if (visiblePartial.length > 0) {
      visiblePartial.pop();
      visiblePartial.unshift(activeItem);
    } else if (visibleName.length > 0) {
      visibleName.pop();
      visibleName.push(activeItem);
    } else if (visibleSlug.length > 0) {
      visibleSlug.pop();
      visibleSlug.push(activeItem);
    }
  }
  return {
    visible:
      visibleSlug.length === 0 && visibleName.length === 0
        ? visiblePartial
        : [...visibleSlug, ...visibleName, ...visiblePartial],
    total,
  };
}

function capTenantItems<T extends { id: string }>(
  items: readonly T[],
  activeTenantId?: string,
  limit = MAX_VISIBLE_TENANTS,
): { visible: T[]; total: number } {
  const cap = normalizeLimit(limit, MAX_VISIBLE_TENANTS);
  const total = items.length;
  if (total === 0 || cap === 0) return { visible: [], total };
  if (total <= cap) return { visible: [...items], total };
  const visible = items.slice(0, cap);
  if (activeTenantId && !visible.some((item) => item.id === activeTenantId)) {
    for (let i = cap; i < total; i++) {
      const item = items[i]!;
      if (item.id === activeTenantId) {
        visible.pop();
        visible.unshift(item);
        break;
      }
    }
  }
  return { visible, total };
}

function isMembershipDisabled(membership: TenantMembership, superAdmin: boolean): boolean {
  if (superAdmin) return false;
  const clientOnly = !membershipHasAdminAccess(membership);
  const canRecoverDeleting = membership.status === "deleting" && membership.role === "tenant_admin";
  return !canRecoverDeleting && (membership.status !== "active" || clientOnly);
}

export function TenantSwitcherMenu({
  open,
  search,
  onSearchChange,
  onClose,
}: {
  open: boolean;
  search: string;
  onSearchChange: (value: string) => void;
  onClose: () => void;
}) {
  const { t } = useTranslation(["shell", "status", "common"]);
  const me = useMe();
  const tenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const navigate = useNavigate();
  const pathname = useLocation({ select: (location) => location.pathname });
  const [activeValue, setActiveValue] = useState("");
  const needle = search.trim().toLowerCase();
  const debounced = useDebouncedValue(search.trim());
  const superAdmin = me.user.is_super_admin;
  const others = useQuery({
    ...platformTenantSearchQuery(debounced),
    enabled: superAdmin && open,
    placeholderData: keepPreviousData,
  });
  const memberIDs = getMemberIdSet(me.tenants);
  const indexedMemberships = indexSearchableTenants(me.tenants);
  const activeTenantId = !platform ? tenant?.id : undefined;
  const myTenants = selectVisibleTenants(indexedMemberships, needle, activeTenantId);
  const rawOtherTenants = (others.data?.items ?? []).filter((x) => !memberIDs.has(x.id));
  const otherTenants = capTenantItems(rawOtherTenants, activeTenantId);
  const platformLabel = t("tenantSwitcher.platform");
  const showPlatform =
    superAdmin && (needle === "" || platformLabel.toLowerCase().includes(needle));

  const selectableValues: string[] = [];
  if (showPlatform) selectableValues.push("platform");
  for (let i = 0; i < myTenants.visible.length; i++) {
    const m = myTenants.visible[i]!;
    if (!isMembershipDisabled(m, superAdmin)) {
      selectableValues.push(`mine ${m.id}`);
    }
  }
  if (superAdmin) {
    for (let i = 0; i < otherTenants.visible.length; i++) {
      selectableValues.push(`other ${otherTenants.visible[i]!.id}`);
    }
  }
  const effectiveValue =
    activeValue && selectableValues.includes(activeValue)
      ? activeValue
      : (selectableValues[0] ?? "");

  const go = (slug: string, status?: string) => {
    onClose();
    const to =
      !superAdmin && status === "deleting" ? "/t/$tenantSlug/settings" : tenantSection(pathname);
    void navigate({ to, params: { tenantSlug: slug } });
  };

  return (
    <Command
      shouldFilter={false}
      label={t("tenantSwitcher.label")}
      value={effectiveValue}
      onValueChange={setActiveValue}
    >
      <CommandInput
        value={search}
        onValueChange={onSearchChange}
        placeholder={t("tenantSwitcher.search")}
        aria-label={t("tenantSwitcher.search")}
      />
      <CommandList aria-label={t("tenantSwitcher.label")}>
        <CommandEmpty>
          {others.isFetching ? <Spinner className="mx-auto" /> : t("tenantSwitcher.empty")}
        </CommandEmpty>
        {showPlatform ? (
          <CommandGroup>
            <CommandItem
              value="platform"
              data-checked={platform}
              onSelect={() => {
                onClose();
                void navigate({ to: "/platform" });
              }}
            >
              <ShieldIcon />
              {platformLabel}
            </CommandItem>
          </CommandGroup>
        ) : null}
        {myTenants.visible.length > 0 ? (
          <CommandGroup heading={t("tenantSwitcher.myTenants")}>
            {myTenants.visible.map((m) => {
              const clientOnly = !superAdmin && !membershipHasAdminAccess(m);
              const disabled = isMembershipDisabled(m, superAdmin);
              const roleKey =
                m.role === "member" && m.manages_projects === true ? "project_admin" : m.role;
              return (
                <CommandItem
                  key={m.id}
                  value={`mine ${m.id}`}
                  data-checked={!platform && tenant?.id === m.id}
                  disabled={disabled}
                  onSelect={() => go(m.slug, m.status)}
                >
                  <span className="flex-1 truncate">{m.name}</span>
                  {m.status === "deleting" ? (
                    <Badge variant="outline">{t("status:tenant.deleting")}</Badge>
                  ) : m.status !== "active" ? (
                    <Badge variant="outline">{t("shell:tenantSwitcher.suspended")}</Badge>
                  ) : clientOnly ? (
                    <Badge variant="outline">{t("shell:tenantSwitcher.clientOnly")}</Badge>
                  ) : (
                    <Badge variant="secondary">{t(`shell:roles.${roleKey}`)}</Badge>
                  )}
                </CommandItem>
              );
            })}
            {myTenants.total > myTenants.visible.length ? (
              <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                {t("common:search.refineCount", {
                  count: myTenants.visible.length,
                  total: myTenants.total,
                })}
              </p>
            ) : null}
          </CommandGroup>
        ) : null}
        {superAdmin && otherTenants.visible.length > 0 ? (
          <CommandGroup heading={t("tenantSwitcher.allTenants")}>
            {otherTenants.visible.map((x) => (
              <CommandItem
                key={x.id}
                value={`other ${x.id}`}
                data-checked={!platform && tenant?.id === x.id}
                onSelect={() => go(x.slug, x.status)}
              >
                <span className="flex-1 truncate">{x.name}</span>
                {x.status === "deleting" ? (
                  <Badge variant="outline">{t("status:tenant.deleting")}</Badge>
                ) : x.status !== "active" ? (
                  <Badge variant="outline">{t("shell:tenantSwitcher.suspended")}</Badge>
                ) : null}
              </CommandItem>
            ))}
            {otherTenants.total > otherTenants.visible.length ? (
              <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                {t("common:search.refineCount", {
                  count: otherTenants.visible.length,
                  total: otherTenants.total,
                })}
              </p>
            ) : others.data?.next_page_token ? (
              <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                {t("tenantSwitcher.refine")}
              </p>
            ) : null}
          </CommandGroup>
        ) : null}
      </CommandList>
    </Command>
  );
}
