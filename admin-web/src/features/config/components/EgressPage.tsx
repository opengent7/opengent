import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { InboxIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Label } from "~/components/ui/label";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { configKeys, egressPendingCountQuery, egressPresetsQuery } from "~/features/config/api";
import type { RequestStatus } from "~/features/config/components/EgressRequestsTable";
import { EgressRulesTable } from "~/features/config/components/EgressRulesTable";
import { EGRESS_MAIN_TABS, type EgressMainTab, type EgressTab } from "~/features/config/search";
import { useApiMutation } from "~/hooks/useApiMutation";

const loadEgressBlocksTab = () =>
  import("~/features/config/components/EgressBlocksTab").then((m) => ({
    default: m.EgressBlocksTab,
  }));

const loadEgressRequestsTable = () =>
  import("~/features/config/components/EgressRequestsTable").then((m) => ({
    default: m.EgressRequestsTable,
  }));

export type EgressSearch = {
  tab: EgressTab;
  status: RequestStatus;
  instance?: string;
  host?: string;
  since?: string;
  until?: string;
  cursor?: string;
};

type Preset = { key: string; enabled: boolean; domains: string[] };
type EgressPageProps = { tenant: string; search: EgressSearch };
type PresetsProps = { tenant: string };

export function EgressPage({ tenant, search }: EgressPageProps) {
  const { t } = useTranslation(["config", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/config/egress" });
  const set = (patch: Partial<EgressSearch>) =>
    void navigate({ search: { ...search, ...patch }, replace: true });
  const pending = useQuery(egressPendingCountQuery(tenant));
  const pendingCount = pending.data ?? 0;
  const mainTab: EgressMainTab = search.tab === "blocks" ? "blocks" : "rules";
  const requestsOpen = search.tab === "requests";
  const openRequests = () => set({ tab: "requests", status: "pending", cursor: undefined });
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.egress")}
        actions={
          <Button variant="outline" onClick={openRequests}>
            <InboxIcon data-icon="inline-start" />
            {t("config:egress.tabs.requests")}
            {pendingCount > 0 ? <Badge className="ml-1">{pendingCount}</Badge> : null}
          </Button>
        }
      />
      <Tabs value={mainTab} onValueChange={(v) => set({ tab: v as EgressTab, cursor: undefined })}>
        <TabsList variant="line">
          {EGRESS_MAIN_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`config:egress.tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="rules" className="flex flex-col gap-4 pt-4">
          {pendingCount > 0 ? (
            <Alert data-testid="egress-pending-banner">
              <InboxIcon />
              <AlertTitle>
                {t("config:egress.pendingBanner.title", { count: pendingCount })}
              </AlertTitle>
              <AlertDescription>{t("config:egress.pendingBanner.description")}</AlertDescription>
              <AlertAction>
                <Button size="sm" variant="outline" onClick={openRequests}>
                  {t("config:egress.pendingBanner.review")}
                </Button>
              </AlertAction>
            </Alert>
          ) : null}
          <Presets tenant={tenant} />
          <EgressRulesTable tenant={tenant} />
        </TabsContent>
        <TabsContent value="blocks" className="pt-4">
          {mainTab === "blocks" ? (
            <LazyPanelBoundary
              load={loadEgressBlocksTab}
              componentProps={{ tenant, search, set }}
            />
          ) : null}
        </TabsContent>
      </Tabs>
      <Sheet
        open={requestsOpen}
        onOpenChange={(open) => {
          if (!open) set({ tab: "rules", status: "pending", cursor: undefined });
        }}
      >
        <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-5xl">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>{t("config:egress.tabs.requests")}</SheetTitle>
            <SheetDescription>{t("config:egress.requestsSheet.description")}</SheetDescription>
          </SheetHeader>
          <div className="flex-1 overflow-y-auto px-6 py-5">
            {requestsOpen ? (
              <LazyPanelBoundary
                load={loadEgressRequestsTable}
                componentProps={{
                  tenant,
                  status: search.status,
                  onStatusChange: (status: RequestStatus) => set({ status }),
                  canDecide: true,
                }}
              />
            ) : null}
          </div>
        </SheetContent>
      </Sheet>
    </div>
  );
}

function Presets({ tenant }: PresetsProps) {
  const { t } = useTranslation("config");
  const query = useQuery(egressPresetsQuery(tenant));
  const toggle = useApiMutation({
    mutationFn: (v: { key: string; enabled: boolean }) =>
      api.egress.setPreset({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { preset: v.key as never },
        body: { enabled: v.enabled },
      }),
    invalidate: [configKeys.egress(tenant)],
    success: (_, v) => (v.enabled ? t("egress.presetEnabled") : t("egress.presetDisabled")),
  });
  if (query.isPending) return <Skeleton className="h-16" />;
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <section
      aria-label={t("egress.tabs.presets")}
      className="flex flex-col gap-2 rounded-lg border bg-card p-3"
    >
      <div className="flex items-center gap-1.5">
        <h2 className="text-sm font-medium">{t("egress.tabs.presets")}</h2>
        <HelpTip content={t("egress.presetsHelp")} />
      </div>
      <div className="flex flex-wrap gap-2">
        {(query.data.items as Preset[]).map((p) => {
          const label = t(`egress.presets.${p.key}` as never, { defaultValue: p.key });
          const id = `egress-preset-${p.key}`;
          return (
            <div
              key={p.key}
              data-testid={id}
              className="flex items-center gap-2 rounded-full border bg-background py-1 pr-2 pl-1.5"
            >
              <Switch
                id={id}
                size="sm"
                checked={p.enabled}
                aria-label={label}
                disabled={toggle.isPending}
                onCheckedChange={(enabled) => toggle.mutate({ key: p.key, enabled })}
              />
              <Label htmlFor={id} className="text-xs font-medium">
                {label}
              </Label>
              <HelpTip
                label={t("egress.presetDomainsLabel", { name: label })}
                content={
                  p.domains.length === 0 ? (
                    t("egress.presetEmpty")
                  ) : (
                    <span className="flex flex-wrap gap-1">
                      {p.domains.map((d) => (
                        <Badge key={d} variant="outline" className="font-mono">
                          {d}
                        </Badge>
                      ))}
                    </span>
                  )
                }
              />
            </div>
          );
        })}
      </div>
    </section>
  );
}
