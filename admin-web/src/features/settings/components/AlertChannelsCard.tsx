import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BellIcon,
  PencilIcon,
  PlusIcon,
  RotateCcwIcon,
  SendIcon,
  ShieldCheckIcon,
  Trash2Icon,
} from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { alertChannelsQuery, alertDeliveriesQuery, settingsKeys } from "~/features/settings/api";
import { useEndpointProbe } from "~/features/settings/components/useEndpointProbe";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type AlertChannel = components["schemas"]["AlertChannel"];
type AlertChannelType = components["schemas"]["AlertChannelType"];

const CHANNEL_TYPES: AlertChannelType[] = ["webhook", "slack", "feishu", "dingtalk", "email"];

const loadAlertChannelDialog = () =>
  import("~/features/settings/components/AlertChannelDialog").then((m) => ({
    default: m.AlertChannelDialog,
  }));

const channelHaystackCache = new WeakMap<AlertChannel, string>();

function getChannelBaseHaystack(ch: AlertChannel): string {
  let hay = channelHaystackCache.get(ch);
  if (hay === undefined) {
    hay =
      `${ch.name} ${ch.channel_type} ${ch.url_host ?? ""} ${ch.recipients.join(" ")}`.toLowerCase();
    channelHaystackCache.set(ch, hay);
  }
  return hay;
}

export function AlertChannelsCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const qc = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const channels = useQuery(alertChannelsQuery(tenant));
  const [editing, setEditing] = useState<AlertChannel | "new" | null>(null);
  const [deleting, setDeleting] = useState<AlertChannel | null>(null);
  const searchInputRef = useRef<SearchInputHandle>(null);
  const [committedSearch, setCommittedSearch] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const [typeFilter, setTypeFilter] = useState<AlertChannelType | undefined>();
  const [deliveryChannelFilter, setDeliveryChannelFilter] = useState<string>("__all__");
  const [deliveriesOpenFor, setDeliveriesOpenFor] = useState<string | null>(null);
  const deliveriesOpen = deliveriesOpenFor === tenant;
  const [showAllDeliveries, setShowAllDeliveries] = useState(false);
  const items = channels.data?.items ?? [];
  const channelTypeLabels: Record<AlertChannelType, string> = {
    webhook: t("settings:alerts.types.webhook"),
    slack: t("settings:alerts.types.slack"),
    feishu: t("settings:alerts.types.feishu"),
    dingtalk: t("settings:alerts.types.dingtalk"),
    email: t("settings:alerts.types.email"),
  };
  const channelTypeLower: Record<AlertChannelType, string> = {
    webhook: channelTypeLabels.webhook.toLowerCase(),
    slack: channelTypeLabels.slack.toLowerCase(),
    feishu: channelTypeLabels.feishu.toLowerCase(),
    dingtalk: channelTypeLabels.dingtalk.toLowerCase(),
    email: channelTypeLabels.email.toLowerCase(),
  };
  const needle = (committedSearch ?? "").trim().toLowerCase();
  const hasChannelFilters = Boolean(hasSearchText || needle || typeFilter);
  const filteredChannels = items.filter((ch) => {
    if (typeFilter && ch.channel_type !== typeFilter) return false;
    if (!needle) return true;
    return (
      getChannelBaseHaystack(ch).includes(needle) ||
      channelTypeLower[ch.channel_type].includes(needle)
    );
  });
  const {
    range: channelRows,
    ref: channelsScroller,
    enabled: virtualizeChannels,
    scrollToRow: scrollChannelsToRow,
  } = useRowWindow<HTMLDivElement>(
    channels.isPending || channels.isError ? 0 : filteredChannels.length,
    56,
    560,
    50,
  );
  const visibleChannels = filteredChannels.slice(channelRows.startIndex, channelRows.endIndex);
  const resetChannelFilters = () => {
    scrollChannelsToRow(0);
    searchInputRef.current?.clear();
    setCommittedSearch(undefined);
    setTypeFilter(undefined);
  };
  const activeDeliveryChannelFilter =
    deliveryChannelFilter !== "__all__" &&
    channels.isSuccess &&
    !items.some((ch) => ch.id === deliveryChannelFilter)
      ? "__all__"
      : deliveryChannelFilter;
  const deliveries = useQuery({
    ...alertDeliveriesQuery(
      tenant,
      activeDeliveryChannelFilter === "__all__" ? undefined : activeDeliveryChannelFilter,
    ),
    enabled: deliveriesOpen,
  });

  const tenantHeaders = { "X-OpenGent-Tenant": tenant };

  const remove = useApiMutation({
    mutationFn: (ch: AlertChannel) =>
      api.tenants.deleteAlertChannel({ path: { channel: ch.id }, headers: tenantHeaders }),
    invalidate: [settingsKeys.alertChannels(tenant), settingsKeys.alertDeliveriesAll(tenant)],
    success: t("settings:alerts.deleted"),
    onSuccess: (_data, ch) => {
      setDeleting(null);
      setDeliveryChannelFilter((prev) => (prev === ch.id ? "__all__" : prev));
    },
  });

  const { testingIds, probe: testChannel } = useEndpointProbe<AlertChannel>({
    mutationFn: (ch) =>
      api.tenants.testAlertChannel({ path: { channel: ch.id }, headers: tenantHeaders }),
    okTitle: (ch, ms) => t("settings:alerts.testOk", { name: ch.name, ms }),
    failedTitle: (ch, reason) => t("settings:alerts.testFailed", { name: ch.name, reason }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: settingsKeys.alertDeliveriesAll(tenant) });
    },
  });

  const deliveryRows = deliveries.data?.items ?? [];
  const channelNames = new Map(items.map((ch) => [ch.id, ch.name]));

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle>{t("settings:alerts.title")}</CardTitle>
          <CardAction>
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("settings:alerts.create")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-5">
          {channels.isPending ? (
            <Skeleton className="h-32" />
          ) : channels.isError ? (
            <ErrorAlert error={channels.error} onRetry={() => void channels.refetch()} />
          ) : items.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <BellIcon />
                </EmptyMedia>
                <EmptyTitle>{t("settings:alerts.empty")}</EmptyTitle>
                <EmptyDescription>{t("settings:alerts.emptyDescription")}</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : (
            <div className="flex flex-col gap-3">
              <div className="flex flex-wrap items-center gap-2">
                <DebouncedSearchInput
                  ref={searchInputRef}
                  className="w-64"
                  value={committedSearch}
                  onCommit={(next) => {
                    scrollChannelsToRow(0);
                    setCommittedSearch(next);
                  }}
                  onHasTextChange={setHasSearchText}
                  placeholder={t("settings:alerts.searchPlaceholder")}
                  aria-label={t("settings:alerts.searchPlaceholder")}
                />
                <FilterSelect
                  label={t("settings:alerts.type")}
                  allLabel={t("settings:alerts.allTypes")}
                  value={typeFilter}
                  options={CHANNEL_TYPES.map((ct) => ({
                    value: ct,
                    label: channelTypeLabels[ct],
                  }))}
                  onChange={(v) => {
                    scrollChannelsToRow(0);
                    setTypeFilter(v as AlertChannelType | undefined);
                  }}
                />
                {hasChannelFilters ? (
                  <Button variant="ghost" size="sm" onClick={resetChannelFilters}>
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
              </div>
              <div className="overflow-x-auto">
                <Table
                  containerRef={channelsScroller}
                  containerClassName={
                    virtualizeChannels ? "max-h-[560px] overflow-y-auto" : undefined
                  }
                >
                  <TableHeader
                    className={virtualizeChannels ? "sticky top-0 z-10 bg-muted" : undefined}
                  >
                    <TableRow>
                      <TableHead>{t("settings:alerts.name")}</TableHead>
                      <TableHead>{t("settings:alerts.type")}</TableHead>
                      <TableHead>{t("settings:alerts.target")}</TableHead>
                      <TableHead>{t("settings:alerts.eventsColumn")}</TableHead>
                      <TableHead className="w-36 text-right">{t("common:table.actions")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {filteredChannels.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={5} className="py-6 text-center">
                          <div className="flex flex-col items-center gap-2 text-xs text-muted-foreground">
                            <span>{t("common:table.noMatch")}</span>
                            <Button variant="outline" size="sm" onClick={resetChannelFilters}>
                              {t("common:actions.resetFilters")}
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    ) : null}
                    {channelRows.topSpacer > 0 ? (
                      <tr aria-hidden="true" data-slot="table-spacer">
                        <td
                          colSpan={5}
                          style={{ height: channelRows.topSpacer, padding: 0, border: 0 }}
                        />
                      </tr>
                    ) : null}
                    {visibleChannels.map((ch) => (
                      <TableRow key={ch.id} style={virtualizeChannels ? { height: 56 } : undefined}>
                        <TableCell>
                          <div className="flex items-center gap-2">
                            <span className="font-medium">{ch.name}</span>
                            <Badge variant={ch.enabled ? "secondary" : "outline"}>
                              {ch.enabled
                                ? t("settings:alerts.enabled")
                                : t("settings:alerts.disabled")}
                            </Badge>
                          </div>
                        </TableCell>
                        <TableCell>
                          <div className="flex flex-wrap items-center gap-1">
                            <Badge variant="outline">{channelTypeLabels[ch.channel_type]}</Badge>
                            {ch.has_secret ? (
                              <Badge variant="secondary" className="gap-1 text-xs">
                                <ShieldCheckIcon className="size-3" />
                                {t("settings:alerts.signedBadge")}
                              </Badge>
                            ) : null}
                          </div>
                        </TableCell>
                        <TableCell className="max-w-52">
                          <div className="truncate font-mono text-xs text-muted-foreground">
                            {ch.channel_type === "email"
                              ? ch.recipients.join(", ")
                              : (ch.url_host ?? "—")}
                          </div>
                          {ch.header_names.length > 0 ? (
                            <div className="mt-1 flex flex-wrap gap-1">
                              {ch.header_names.map((h) => (
                                <Badge key={h} variant="outline" className="font-mono text-xs">
                                  {h}
                                </Badge>
                              ))}
                            </div>
                          ) : null}
                        </TableCell>
                        <TableCell>
                          {ch.events.length === 0 ? (
                            <span className="text-xs text-muted-foreground">
                              {t("settings:alerts.allEvents")}
                            </span>
                          ) : (
                            <div className="flex flex-wrap gap-1">
                              {ch.events.map((ev) => (
                                <Badge key={ev} variant="outline" className="text-xs">
                                  {t(`settings:alerts.eventNames.${ev}`)}
                                </Badge>
                              ))}
                            </div>
                          )}
                        </TableCell>
                        <TableCell className="text-right">
                          <div className="inline-flex items-center gap-1">
                            <Button
                              size="icon-sm"
                              variant="ghost"
                              aria-label={t("settings:alerts.test")}
                              disabled={testingIds.has(ch.id)}
                              onClick={() => testChannel.mutate(ch)}
                            >
                              {testingIds.has(ch.id) ? (
                                <Spinner />
                              ) : (
                                <SendIcon className="size-3.5" />
                              )}
                            </Button>
                            <Button
                              size="icon-sm"
                              variant="ghost"
                              aria-label={t("common:actions.edit")}
                              onClick={() => setEditing(ch)}
                            >
                              <PencilIcon className="size-3.5" />
                            </Button>
                            <Button
                              size="icon-sm"
                              variant="ghost"
                              aria-label={t("common:actions.delete")}
                              onClick={() => setDeleting(ch)}
                            >
                              <Trash2Icon className="size-3.5 text-destructive" />
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    ))}
                    {channelRows.bottomSpacer > 0 ? (
                      <tr aria-hidden="true" data-slot="table-spacer">
                        <td
                          colSpan={5}
                          style={{ height: channelRows.bottomSpacer, padding: 0, border: 0 }}
                        />
                      </tr>
                    ) : null}
                  </TableBody>
                </Table>
              </div>
            </div>
          )}

          {deliveriesOpen ||
          !deliveries.isSuccess ||
          deliveryRows.length > 0 ||
          activeDeliveryChannelFilter !== "__all__" ? (
            <AdvancedSection
              title={t("settings:alerts.deliveriesTitle")}
              badge={deliveryRows.length > 0 ? String(deliveryRows.length) : undefined}
              open={deliveriesOpen}
              onOpenChange={(next) => setDeliveriesOpenFor(next ? tenant : null)}
              testId="alert-deliveries-section"
            >
              {items.length > 1 ? (
                <div className="flex justify-end">
                  <OptionSelect
                    className="w-44"
                    label={t("settings:alerts.columns.channel")}
                    value={activeDeliveryChannelFilter}
                    options={[
                      { value: "__all__", label: t("settings:alerts.allChannels") },
                      ...items.map((ch) => ({ value: ch.id, label: ch.name })),
                    ]}
                    onChange={setDeliveryChannelFilter}
                  />
                </div>
              ) : null}
              {deliveries.isError ? (
                <ErrorAlert error={deliveries.error} onRetry={() => void deliveries.refetch()} />
              ) : deliveries.isPending ? (
                <Skeleton className="h-24" />
              ) : (
                <div className="overflow-x-auto">
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>{t("settings:alerts.columns.time")}</TableHead>
                        <TableHead>{t("settings:alerts.columns.channel")}</TableHead>
                        <TableHead>{t("settings:alerts.columns.event")}</TableHead>
                        <TableHead>{t("settings:alerts.columns.status")}</TableHead>
                        <TableHead>{t("settings:alerts.columns.code")}</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {deliveryRows.length === 0 ? (
                        <TableRow>
                          <TableCell
                            colSpan={5}
                            className="py-4 text-center text-xs text-muted-foreground"
                          >
                            {t("settings:alerts.deliveriesEmpty")}
                          </TableCell>
                        </TableRow>
                      ) : null}
                      {(showAllDeliveries ? deliveryRows : deliveryRows.slice(0, 10)).map((d) => (
                        <TableRow key={d.id}>
                          <TableCell className="font-mono text-xs text-muted-foreground">
                            {formatDateTime(d.created_at)}
                          </TableCell>
                          <TableCell className="text-xs font-medium">
                            {channelNames.get(d.channel_id) ?? d.channel_id}
                          </TableCell>
                          <TableCell className="text-xs">
                            {t(`settings:alerts.eventNames.${d.event_type as never}`, {
                              defaultValue: d.event_type,
                            })}
                          </TableCell>
                          <TableCell>
                            <Badge
                              variant={
                                d.status === "delivered"
                                  ? "secondary"
                                  : d.status === "failed"
                                    ? "destructive"
                                    : "outline"
                              }
                            >
                              {t(`settings:alerts.deliveryStatuses.${d.status}`)}
                            </Badge>
                          </TableCell>
                          <TableCell className="font-mono text-xs text-muted-foreground">
                            {d.status_code || "—"} / #{d.attempt_count}
                            {d.error_class ? ` (${d.error_class})` : ""}
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </div>
              )}
              {!deliveries.isPending && !deliveries.isError && deliveryRows.length > 10 ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="self-start text-xs"
                  onClick={() => setShowAllDeliveries((prev) => !prev)}
                >
                  {showAllDeliveries
                    ? t("settings:alerts.showFewerDeliveries")
                    : t("settings:alerts.showAllDeliveries", {
                        count: deliveryRows.length,
                      })}
                </Button>
              ) : null}
            </AdvancedSection>
          ) : null}
        </CardContent>
      </Card>

      {editing ? (
        <LazyDeferredDialog
          load={loadAlertChannelDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}

      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("settings:alerts.deleteTitle")}
          description={t("settings:alerts.deleteDescription", { name: deleting.name })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </>
  );
}
