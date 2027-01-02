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
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { SearchInput } from "~/components/SearchInput";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { alertChannelsQuery, alertDeliveriesQuery, settingsKeys } from "~/features/settings/api";
import {
  type HeaderRow,
  HeadersEditorField,
  parseHeaderRows,
} from "~/features/settings/components/HeadersEditorField";
import { useEndpointProbe } from "~/features/settings/components/useEndpointProbe";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type AlertChannel = components["schemas"]["AlertChannel"];
type AlertChannelType = components["schemas"]["AlertChannelType"];
type AlertEventType = components["schemas"]["AlertEventType"];

const CHANNEL_TYPES: AlertChannelType[] = ["webhook", "slack", "feishu", "dingtalk", "email"];
const ALERT_EVENTS: AlertEventType[] = [
  "budget_threshold",
  "budget_exceeded",
  "provider_cooldown",
  "failover_exhausted",
  "model_sync_disabled",
  "key_rotation_failed",
];

const EMAIL_SCHEMA = z.email();

function parseRecipients(raw: string): string[] {
  return [
    ...new Set(
      raw
        .split(/[,\n]/)
        .map((s) => s.trim())
        .filter(Boolean),
    ),
  ];
}

function isValidAlertUrl(raw: string): boolean {
  if (!raw || raw.length > 1024 || /\s/.test(raw) || raw.includes("#")) return false;
  try {
    const u = new URL(raw);
    return u.protocol === "https:" && u.host !== "" && !u.username && !u.password && u.hash === "";
  } catch {
    return false;
  }
}

export function AlertChannelsCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const qc = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const channels = useQuery(alertChannelsQuery(tenant));
  const [editing, setEditing] = useState<AlertChannel | "new" | null>(null);
  const [deleting, setDeleting] = useState<AlertChannel | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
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
  const needle = deferredSearch.trim().toLowerCase();
  const hasChannelFilters = Boolean(searchText.trim() || typeFilter);
  const filteredChannels = items.filter((ch) => {
    if (typeFilter && ch.channel_type !== typeFilter) return false;
    if (!needle) return true;
    const hay = [
      ch.name,
      ch.channel_type,
      channelTypeLabels[ch.channel_type],
      ch.url_host ?? "",
      ch.recipients.join(" "),
    ]
      .join(" ")
      .toLowerCase();
    return hay.includes(needle);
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
    setSearchText("");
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
                <SearchInput
                  value={searchText}
                  onChange={(next) => {
                    scrollChannelsToRow(0);
                    setSearchText(next);
                  }}
                  placeholder={t("settings:alerts.searchPlaceholder")}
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
        <AlertChannelDialog
          tenant={tenant}
          initial={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("settings:alerts.deleteTitle")}
        description={t("settings:alerts.deleteDescription", { name: deleting?.name ?? "" })}
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (deleting) await remove.mutateAsync(deleting);
        }}
      />
    </>
  );
}

function AlertChannelDialog({
  tenant,
  initial,
  onClose,
}: {
  tenant: string;
  initial: AlertChannel | null;
  onClose: () => void;
}) {
  const { t } = useTranslation(["settings", "common"]);
  const [name, setName] = useState(initial?.name ?? "");
  const [channelType, setChannelType] = useState<AlertChannelType>(
    initial?.channel_type ?? "webhook",
  );
  const [enabled, setEnabled] = useState(initial?.enabled ?? true);
  const [url, setUrl] = useState("");
  const [secret, setSecret] = useState("");
  const [clearSecret, setClearSecret] = useState(false);
  const [headerRows, setHeaderRows] = useState<HeaderRow[]>([]);
  const [clearHeaders, setClearHeaders] = useState(false);
  const [recipientsText, setRecipientsText] = useState((initial?.recipients ?? []).join(", "));
  const initialHasCustomEvents = (initial?.events?.length ?? 0) > 0;
  const [eventMode, setEventMode] = useState<"all" | "custom">(
    initialHasCustomEvents ? "custom" : "all",
  );
  const [events, setEvents] = useState<AlertEventType[]>(initial?.events ?? []);
  const [nameTouched, setNameTouched] = useState(false);
  const [urlTouched, setUrlTouched] = useState(false);
  const [recipientsTouched, setRecipientsTouched] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const isEmail = channelType === "email";
  const isWebhook = channelType === "webhook";
  const nameTrimmed = name.trim();
  const nameValid =
    nameTrimmed.length > 0 && Array.from(nameTrimmed).length <= 80 && !/[\r\n\0]/.test(nameTrimmed);
  const urlTrimmed = url.trim();
  const urlValid = initial
    ? urlTrimmed === "" || isValidAlertUrl(urlTrimmed)
    : isValidAlertUrl(urlTrimmed);
  const parsedUrlHost = (() => {
    if (!urlTrimmed || !isValidAlertUrl(urlTrimmed)) return "";
    try {
      return new URL(urlTrimmed).host.toLowerCase();
    } catch {
      return "";
    }
  })();
  const originChanged =
    Boolean(initial) &&
    !isEmail &&
    Boolean(parsedUrlHost) &&
    Boolean(initial?.url_host) &&
    parsedUrlHost !== initial!.url_host!.toLowerCase();
  const parsedHeaders =
    !isWebhook || (!originChanged && clearHeaders)
      ? { headers: undefined, invalidLines: [] as number[], tooMany: false }
      : parseHeaderRows(headerRows, { forbidOpenGentPrefix: true });
  const recipients = parseRecipients(recipientsText);
  const invalidRecipients = recipients.filter((r) => !EMAIL_SCHEMA.safeParse(r).success);
  const recipientsValid =
    recipients.length > 0 && recipients.length <= 20 && invalidRecipients.length === 0;
  const secretTrimmed = secret.trim();
  const secretValid =
    (!originChanged && clearSecret) ||
    (secretTrimmed.length <= 512 && !/[\r\n\0]/.test(secretTrimmed));
  const nameInvalid = (nameTouched || name !== "") && !nameValid;
  const recipientsInvalid = (recipientsTouched || recipientsText !== "") && !recipientsValid;
  const urlInvalid = (urlTrimmed !== "" || urlTouched) && !urlValid;
  const headersInvalid = parsedHeaders.invalidLines.length > 0 || parsedHeaders.tooMany;
  const eventsValid = eventMode === "all" || events.length > 0;
  const effectiveEvents = eventMode === "all" ? [] : events;
  const valid =
    nameValid &&
    secretValid &&
    !headersInvalid &&
    eventsValid &&
    (isEmail ? recipientsValid : urlValid);

  const handleChannelTypeChange = (next: AlertChannelType) => {
    setChannelType(next);
    setUrlTouched(false);
    setRecipientsTouched(false);
    if (next === "email") {
      setUrl("");
      setSecret("");
      setClearSecret(false);
      setHeaderRows([]);
      setClearHeaders(false);
    } else {
      setRecipientsText("");
      if (next === "slack") {
        setSecret("");
        setClearSecret(false);
      }
      if (next !== "webhook") {
        setHeaderRows([]);
        setClearHeaders(false);
      }
    }
  };

  const save = useApiMutation({
    mutationFn: () => {
      const headersPayload = isWebhook
        ? !originChanged && clearHeaders
          ? {}
          : parsedHeaders.headers !== undefined
            ? parsedHeaders.headers
            : originChanged && (initial?.header_names.length ?? 0) > 0
              ? {}
              : undefined
        : undefined;
      const shouldClearSecret =
        (!originChanged && clearSecret) ||
        (originChanged && Boolean(initial?.has_secret) && secret.trim() === "");
      const config: components["schemas"]["AlertChannelConfigInput"] = isEmail
        ? { recipients: parseRecipients(recipientsText) }
        : {
            ...(urlTrimmed ? { url: urlTrimmed } : {}),
            ...(shouldClearSecret
              ? { clear_secret: true }
              : secret.trim()
                ? { secret: secret.trim() }
                : {}),
            ...(headersPayload !== undefined ? { headers: headersPayload } : {}),
          };
      const tenantHeaders = { "X-OpenGent-Tenant": tenant };
      if (initial) {
        const hasConfigChange =
          isEmail ||
          urlTrimmed !== "" ||
          secret.trim() !== "" ||
          shouldClearSecret ||
          headersPayload !== undefined;
        return api.tenants.updateAlertChannel({
          path: { channel: initial.id },
          headers: tenantHeaders,
          body: {
            name: name.trim(),
            enabled,
            events: effectiveEvents,
            ...(hasConfigChange ? { config } : {}),
          },
        });
      }
      return api.tenants.createAlertChannel({
        headers: tenantHeaders,
        body: {
          name: name.trim(),
          channel_type: channelType,
          enabled,
          events: effectiveEvents,
          config,
        },
      });
    },
    invalidate: [settingsKeys.alertChannels(tenant)],
    success: initial ? t("settings:alerts.updated") : t("settings:alerts.created"),
    toastError: false,
    onSuccess: onClose,
  });

  const toggleEvent = (ev: AlertEventType, checked: boolean) => {
    setEvents((prev) => (checked ? [...prev, ev] : prev.filter((x) => x !== ev)));
  };
  const hasHeaderEdits = headerRows.some((r) => r.key.trim() !== "" || r.value.trim() !== "");
  const dirty =
    name !== (initial?.name ?? "") ||
    channelType !== (initial?.channel_type ?? "webhook") ||
    enabled !== (initial?.enabled ?? true) ||
    url !== "" ||
    secret !== "" ||
    clearSecret ||
    hasHeaderEdits ||
    clearHeaders ||
    recipientsText !== (initial?.recipients ?? []).join(", ") ||
    JSON.stringify(effectiveEvents) !== JSON.stringify(initial?.events ?? []);
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("settings:alerts.edit", { name: initial.name })
              : t("settings:alerts.create")}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto pr-1">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field data-invalid={nameInvalid}>
                <FieldLabel htmlFor="alert-name">{t("settings:alerts.name")}</FieldLabel>
                <Input
                  id="alert-name"
                  maxLength={80}
                  aria-invalid={nameInvalid}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  onBlur={() => setNameTouched(true)}
                />
                {nameInvalid ? <FieldError>{t("settings:alerts.nameRequired")}</FieldError> : null}
              </Field>
              <Field>
                <FieldLabel>{t("settings:alerts.type")}</FieldLabel>
                <OptionSelect
                  label={t("settings:alerts.type")}
                  value={channelType}
                  disabled={Boolean(initial)}
                  options={CHANNEL_TYPES.map((ct) => ({
                    value: ct,
                    label: t(`settings:alerts.types.${ct}`),
                  }))}
                  onChange={(v) => handleChannelTypeChange(v as AlertChannelType)}
                />
              </Field>
            </div>
            {isEmail ? (
              <Field data-invalid={recipientsInvalid}>
                <FieldLabel htmlFor="alert-recipients">
                  {t("settings:alerts.recipients")}
                </FieldLabel>
                <Textarea
                  id="alert-recipients"
                  rows={3}
                  className="font-mono text-xs"
                  aria-invalid={recipientsInvalid}
                  placeholder="ops@example.com, security@example.com"
                  value={recipientsText}
                  onChange={(e) => setRecipientsText(e.target.value)}
                  onBlur={() => setRecipientsTouched(true)}
                />
                {recipientsInvalid ? (
                  <FieldError>
                    {recipients.length === 0
                      ? t("settings:alerts.recipientsRequired")
                      : invalidRecipients.length > 0
                        ? t("settings:alerts.recipientsInvalidList", {
                            emails: invalidRecipients.join(", "),
                          })
                        : t("settings:alerts.recipientsInvalid")}
                  </FieldError>
                ) : null}
              </Field>
            ) : (
              <>
                <Field data-invalid={urlInvalid}>
                  <FieldLabel htmlFor="alert-url">{t("settings:alerts.url")}</FieldLabel>
                  <Input
                    id="alert-url"
                    className="font-mono"
                    aria-invalid={urlInvalid}
                    placeholder="https://hooks.example.com/..."
                    value={url}
                    onChange={(e) => setUrl(e.target.value)}
                    onBlur={() => setUrlTouched(true)}
                  />
                  {urlInvalid ? (
                    <FieldError>{t("settings:alerts.urlInvalid")}</FieldError>
                  ) : initial ? (
                    <FieldDescription>
                      {initial.url_host
                        ? t("settings:alerts.urlKeepHintWithHost", { host: initial.url_host })
                        : t("settings:alerts.urlKeepHint")}
                    </FieldDescription>
                  ) : null}
                </Field>
                {channelType !== "slack" ? (
                  <Field>
                    <FieldLabel htmlFor="alert-secret">{t("settings:alerts.secret")}</FieldLabel>
                    <Input
                      id="alert-secret"
                      type="password"
                      maxLength={512}
                      className="font-mono"
                      disabled={!originChanged && clearSecret}
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                    />
                    {initial ? (
                      <FieldDescription>
                        {originChanged && initial.has_secret
                          ? t("settings:alerts.secretOriginChangeHint")
                          : t("settings:alerts.secretKeepHint")}
                      </FieldDescription>
                    ) : null}
                    {initial?.has_secret && !originChanged ? (
                      <label className="mt-1 flex items-center gap-2 text-xs">
                        <Checkbox
                          checked={clearSecret}
                          onCheckedChange={(c) => {
                            const next = Boolean(c);
                            setClearSecret(next);
                            if (next) setSecret("");
                          }}
                        />
                        <span>{t("settings:alerts.clearSecret")}</span>
                      </label>
                    ) : null}
                  </Field>
                ) : null}
                {isWebhook ? (
                  <HeadersEditorField
                    id="alert-headers"
                    label={t("settings:alerts.headers")}
                    existingNames={initial?.header_names ?? []}
                    originChanged={originChanged}
                    rows={headerRows}
                    onRowsChange={setHeaderRows}
                    clearHeaders={clearHeaders}
                    onClearHeadersChange={setClearHeaders}
                    parsed={parsedHeaders}
                    invalidMessage={t("settings:alerts.headersInvalidStructured")}
                    helpMessage={t("settings:alerts.headersHelp")}
                    tooManyMessage={t("settings:alerts.headersTooMany")}
                  />
                ) : null}
              </>
            )}
            <Field data-invalid={!eventsValid || undefined}>
              <FieldLabel>{t("settings:alerts.eventModeLabel")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("settings:alerts.eventModeLabel")}
                value={[eventMode]}
                onValueChange={(v) => {
                  const next = v[0] as "all" | "custom" | undefined;
                  if (next) setEventMode(next);
                }}
              >
                <ToggleGroupItem value="all">{t("settings:alerts.eventModeAll")}</ToggleGroupItem>
                <ToggleGroupItem value="custom">
                  {t("settings:alerts.eventModeCustom")}
                </ToggleGroupItem>
              </ToggleGroup>
              {eventMode === "custom" ? (
                <div className="grid gap-2 pt-1 sm:grid-cols-2">
                  {ALERT_EVENTS.map((ev) => (
                    <label key={ev} className="flex items-center gap-2 text-xs">
                      <Checkbox
                        checked={events.includes(ev)}
                        onCheckedChange={(c) => toggleEvent(ev, Boolean(c))}
                      />
                      <span>{t(`settings:alerts.eventNames.${ev}`)}</span>
                    </label>
                  ))}
                </div>
              ) : null}
              {!eventsValid ? <FieldError>{t("settings:alerts.eventsRequired")}</FieldError> : null}
            </Field>
            <Field
              orientation="horizontal"
              className="items-center justify-between rounded-md border p-3"
            >
              <FieldLabel htmlFor="alert-enabled">{t("settings:alerts.enabled")}</FieldLabel>
              <Switch id="alert-enabled" checked={enabled} onCheckedChange={setEnabled} />
            </Field>
          </FieldGroup>
        </div>
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={t("common:actions.save")}
          onCancel={guard.requestClose}
          onSubmit={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
          disabled={!valid}
          saving={save.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
