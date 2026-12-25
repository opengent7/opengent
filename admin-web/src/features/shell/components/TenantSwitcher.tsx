import { ChevronsUpDownIcon } from "~/components/icons";
import { lazy, Suspense, useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { useCurrentTenant, useIsPlatformArea } from "~/features/shell/context";

const LazyTenantSwitcherMenu = lazy(() =>
  import("~/features/shell/components/TenantSwitcherMenu").then((m) => ({
    default: m.TenantSwitcherMenu,
  })),
);

export function TenantSwitcher() {
  const { t } = useTranslation("shell");
  const tenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");

  const close = () => {
    setOpen(false);
    setSearch("");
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
        {open ? (
          <Suspense
            fallback={
              <div className="flex items-center justify-center py-6">
                <Spinner />
              </div>
            }
          >
            <LazyTenantSwitcherMenu
              open={open}
              search={search}
              onSearchChange={setSearch}
              onClose={close}
            />
          </Suspense>
        ) : null}
      </PopoverContent>
    </Popover>
  );
}
