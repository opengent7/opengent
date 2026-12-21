import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { ChevronsUpDownIcon, ShieldIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "~/components/ui/command";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { membershipHasAdminAccess } from "~/features/access/permissions";
import { useCurrentTenant, useIsPlatformArea, useMe } from "~/features/shell/context";
import { tenantSection } from "~/features/shell/nav";
import { platformTenantSearchQuery } from "~/features/tenants/api";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

function matches(query: string, ...fields: string[]): boolean {
  const q = query.trim().toLowerCase();
  return q === "" || fields.some((f) => f.toLowerCase().includes(q));
}

export function TenantSwitcher() {
  const { t } = useTranslation(["shell", "status"]);
  const me = useMe();
  const tenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const debounced = useDebouncedValue(search.trim());
  const superAdmin = me.user.is_super_admin;
  const others = useQuery({
    ...platformTenantSearchQuery(debounced),
    enabled: superAdmin && open,
    placeholderData: keepPreviousData,
  });
  const memberIDs = new Set(me.tenants.map((m) => m.id));
  const myTenants = me.tenants.filter((m) => matches(search, m.name, m.slug));
  const otherTenants = (others.data?.items ?? []).filter((x) => !memberIDs.has(x.id));
  const showPlatform = superAdmin && matches(search, t("tenantSwitcher.platform"));

  const close = () => {
    setOpen(false);
    setSearch("");
  };
  const go = (slug: string, status?: string) => {
    close();
    const to =
      !superAdmin && status === "deleting" ? "/t/$tenantSlug/settings" : tenantSection(pathname);
    void navigate({ to, params: { tenantSlug: slug } });
  };
  const current = platform ? t("tenantSwitcher.platform") : tenant?.name;
  const label = current ?? t("tenantSwitcher.label");

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) setSearch("");
      }}
    >
      <PopoverTrigger
        render={
          <Button
            variant="ghost"
            className="min-w-0 max-w-40 gap-1.5 sm:max-w-52 md:max-w-64"
            // external: WCAG 2.5.3 requires accessible names to include visible button text for speech input.
            aria-label={current ? t("tenantSwitcher.labelCurrent", { name: current }) : label}
          />
        }
      >
        <span className="truncate font-medium">{label}</span>
        <ChevronsUpDownIcon data-icon="inline-end" className="text-muted-foreground" />
      </PopoverTrigger>
      <PopoverContent align="start" className="w-72 gap-0 p-0">
        <Command shouldFilter={false} label={t("tenantSwitcher.label")}>
          <CommandInput
            value={search}
            onValueChange={setSearch}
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
                    close();
                    void navigate({ to: "/platform" });
                  }}
                >
                  <ShieldIcon />
                  {t("tenantSwitcher.platform")}
                </CommandItem>
              </CommandGroup>
            ) : null}
            {myTenants.length > 0 ? (
              <CommandGroup heading={t("tenantSwitcher.myTenants")}>
                {myTenants.map((m) => {
                  const clientOnly = !superAdmin && !membershipHasAdminAccess(m);
                  const canRecoverDeleting = m.status === "deleting" && m.role === "tenant_admin";
                  const roleKey =
                    m.role === "member" && m.manages_projects === true ? "project_admin" : m.role;
                  return (
                    <CommandItem
                      key={m.id}
                      value={`mine ${m.id}`}
                      data-checked={!platform && tenant?.id === m.id}
                      disabled={
                        !superAdmin && !canRecoverDeleting && (m.status !== "active" || clientOnly)
                      }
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
              </CommandGroup>
            ) : null}
            {superAdmin && otherTenants.length > 0 ? (
              <CommandGroup heading={t("tenantSwitcher.allTenants")}>
                {otherTenants.map((x) => (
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
                {others.data?.next_page_token ? (
                  <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                    {t("tenantSwitcher.refine")}
                  </p>
                ) : null}
              </CommandGroup>
            ) : null}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
