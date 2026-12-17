import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BellIcon,
  PencilIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  SendIcon,
  ShieldCheckIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { z } from "zod";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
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
import { toast } from "~/components/ui/toast";
import { isForbiddenMcpHeader } from "~/features/capabilities/secretFilter";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { alertChannelsQuery, alertDeliveriesQuery, settingsKeys } from "~/features/settings/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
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

const HEADER_NAME_RE = /^[A-Za-z0-9-]{1,128}$/;
// oxlint-disable-next-line no-control-regex -- 与后端 controlCharPattern 一致，拒绝控制字符。
const CONTROL_RE = /[\x00-\x1f\x7f]/;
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

function parseWebhookHeadersInput(raw: string): {
  headers: Record<string, string> | undefined;
  invalidLines: number[];
  tooMany: boolean;
} {
  const lines = raw.split("\n");
  const out: Record<string, string> = {};
  const invalidLines: number[] = [];
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i]?.trim() ?? "";
    if (!trimmed) continue;
    const idx = trimmed.indexOf(":");
    if (idx <= 0) {
      invalidLines.push(i + 1);
      continue;
    }
    const k = trimmed.slice(0, idx).trim();
    const v = trimmed.slice(idx + 1).trim();
    if (
      !HEADER_NAME_RE.test(k) ||
      isForbiddenMcpHeader(k) ||
      k.toLowerCase().startsWith("x-opengent-") ||
      !v ||
      v.length > 1024 ||
      CONTROL_RE.test(v)
    ) {
      invalidLines.push(i + 1);
      continue;
    }
    out[k] = v;
  }
  const count = Object.keys(out).length;
  return {
    headers: count > 0 ? out : undefined,
    invalidLines,
    tooMany: count > 10,
  };
}

export function AlertChannelsCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const qc = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const channels = useQuery(alertChannelsQuery(tenant));
  const [editing, setEditing] = useState<AlertChannel | "new" | null>(null);
  const [deleting, setDeleting] = useState<AlertChannel | null>(null);
  const [testingIds, setTestingIds] = useState<Set<string>>(() => new Set());
  const [searchText, setSearchText] = useState("");
  const [typeFilter, setTypeFilter] = useState<AlertChannelType | undefined>();
  const [deliveryChannelFilter, setDeliveryChannelFilter] = useState<string>("__all__");
  const [showAllDeliveries, setShowAllDeliveries] = useState(false);
  const items = channels.data?.items ?? [];
  const needle = searchText.trim().toLowerCase();
  const hasChannelFilters = Boolean(needle || typeFilter);
  const filteredChannels = items.filter((ch) => {
    if (typeFilter && ch.channel_type !== typeFilter) return false;
    if (!needle) return true;
    const hay = [
      ch.name,
      ch.channel_type,
      t(`settings:alerts.types.${ch.channel_type}`),
      ch.url_host ?? "",
      ch.recipients.join(" "),
    ]
      .join(" ")
      .toLowerCase();
    return hay.includes(needle);
  });
  const resetChannelFilters = () => {
    setSearchText("");
    setTypeFilter(undefined);
  };
  const activeDeliveryChannelFilter =
    deliveryChannelFilter !== "__all__" &&
    channels.isSuccess &&
    !items.some((ch) => ch.id === deliveryChannelFilter)
      ? "__all__"
      : deliveryChannelFilter;
  // 按通道筛选走服务端 channel_id 参数：接口按 limit 截断，客户端二次过滤会漏掉安静通道的记录。
  const deliveries = useQuery(
    alertDeliveriesQuery(
      tenant,
      activeDeliveryChannelFilter === "__all__" ? undefined : activeDeliveryChannelFilter,
    ),
  );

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

  const testChannel = useMutation({
    mutationFn: (ch: AlertChannel) =>
      api.tenants.testAlertChannel({ path: { channel: ch.id }, headers: tenantHeaders }),
    onMutate: (ch) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.add(ch.id);
        return next;
      }),
    onSuccess: (res, ch) => {
      void qc.invalidateQueries({ queryKey: settingsKeys.alertDeliveriesAll(tenant) });
      if (res.ok) {
        toast.add({
          type: "success",
          title: t("settings:alerts.testOk", { name: ch.name, ms: res.latency_ms }),
        });
      } else {
        toast.add({
          type: "error",
          title: t("settings:alerts.testFailed", {
            name: ch.name,
            reason: res.error_class
              ? `${res.error_class}${res.status_code ? ` (HTTP ${res.status_code})` : ""}`
              : `HTTP ${res.status_code ?? 0}`,
          }),
        });
      }
    },
    onError: (err) => toast.add({ type: "error", title: errorMessage(err) }),
    onSettled: (_data, _err, ch) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.delete(ch.id);
        return next;
      }),
  });

  const deliveryRows = deliveries.data?.items ?? [];

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <BellIcon className="size-4" />
            {t("settings:alerts.title")}
          </CardTitle>
          <CardDescription>{t("settings:alerts.description")}</CardDescription>
          <CardAction>
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("settings:alerts.create")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-5">
          {channels.isPending ? (
            <div className="flex justify-center py-6">
              <Spinner />
            </div>
          ) : channels.isError ? (
            <ErrorAlert error={channels.error} onRetry={() => void channels.refetch()} />
          ) : items.length === 0 ? (
            <div className="rounded-lg border border-dashed p-6 text-center text-sm text-muted-foreground">
              <p className="font-medium text-foreground">{t("settings:alerts.empty")}</p>
              <p className="mt-1 text-xs">{t("settings:alerts.emptyDescription")}</p>
            </div>
          ) : (
            <div className="flex flex-col gap-3">
              <div className="flex flex-wrap items-center gap-2">
                <InputGroup className="w-60">
                  <InputGroupInput
                    aria-label={t("settings:alerts.searchPlaceholder")}
                    placeholder={t("settings:alerts.searchPlaceholder")}
                    value={searchText}
                    onChange={(e) => setSearchText(e.target.value)}
                  />
                  <InputGroupAddon>
                    <SearchIcon />
                  </InputGroupAddon>
                  {searchText ? (
                    <InputGroupAddon align="inline-end">
                      <InputGroupButton
                        aria-label={t("common:actions.clear")}
                        onClick={() => setSearchText("")}
                      >
                        <XIcon />
                      </InputGroupButton>
                    </InputGroupAddon>
                  ) : null}
                </InputGroup>
                <FilterSelect
                  label={t("settings:alerts.type")}
                  allLabel={t("settings:alerts.allTypes")}
                  value={typeFilter}
                  options={CHANNEL_TYPES.map((ct) => ({
                    value: ct,
                    label: t(`settings:alerts.types.${ct}`),
                  }))}
                  onChange={(v) => setTypeFilter(v as AlertChannelType | undefined)}
                />
                {hasChannelFilters ? (
                  <Button variant="ghost" size="sm" onClick={resetChannelFilters}>
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
              </div>
              <div className="overflow-x-auto rounded-md border">
                <Table>
                  <TableHeader>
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
                    {filteredChannels.map((ch) => (
                      <TableRow key={ch.id}>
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
                            <Badge variant="outline">
                              {t(`settings:alerts.types.${ch.channel_type}`)}
                            </Badge>
                            {ch.has_secret ? (
                              <Badge variant="secondary" className="gap-1 text-[10px]">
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
                                <Badge key={h} variant="outline" className="font-mono text-[10px]">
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
                                <Badge key={ev} variant="outline" className="text-[10px]">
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
                  </TableBody>
                </Table>
              </div>
            </div>
          )}

          {deliveries.isPending ||
          deliveries.isError ||
          deliveryRows.length > 0 ||
          activeDeliveryChannelFilter !== "__all__"
            ? (() => {
                const channelNames = new Map(items.map((ch) => [ch.id, ch.name]));
                const visibleDeliveries = deliveryRows;
                return (
                  <div className="flex flex-col gap-2">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h4 className="text-xs font-medium text-muted-foreground">
                        {t("settings:alerts.deliveriesTitle")}
                      </h4>
                      {items.length > 1 ? (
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
                      ) : null}
                    </div>
                    {deliveries.isError ? (
                      <ErrorAlert
                        error={deliveries.error}
                        onRetry={() => void deliveries.refetch()}
                      />
                    ) : deliveries.isPending ? (
                      <Skeleton className="h-24" />
                    ) : (
                      <div className="overflow-x-auto rounded-md border">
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
                            {visibleDeliveries.length === 0 ? (
                              <TableRow>
                                <TableCell
                                  colSpan={5}
                                  className="py-4 text-center text-xs text-muted-foreground"
                                >
                                  {t("settings:alerts.deliveriesEmpty")}
                                </TableCell>
                              </TableRow>
                            ) : null}
                            {(showAllDeliveries
                              ? visibleDeliveries
                              : visibleDeliveries.slice(0, 10)
                            ).map((d) => (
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
                    {!deliveries.isPending &&
                    !deliveries.isError &&
                    visibleDeliveries.length > 10 ? (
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
                              count: visibleDeliveries.length,
                            })}
                      </Button>
                    ) : null}
                  </div>
                );
              })()
            : null}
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
  const [headersText, setHeadersText] = useState("");
  const [clearHeaders, setClearHeaders] = useState(false);
  const [recipientsText, setRecipientsText] = useState((initial?.recipients ?? []).join(", "));
  const [events, setEvents] = useState<AlertEventType[]>(initial?.events ?? []);
  const [nameTouched, setNameTouched] = useState(false);
  const [urlTouched, setUrlTouched] = useState(false);
  const [recipientsTouched, setRecipientsTouched] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const isEmail = channelType === "email";
  const isWebhook = channelType === "webhook";
  const parsedHeaders =
    !isWebhook || clearHeaders
      ? { headers: undefined, invalidLines: [] as number[], tooMany: false }
      : parseWebhookHeadersInput(headersText);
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
  const originNeedsSecretRotation =
    originChanged && Boolean(initial?.has_secret) && !clearSecret && secret.trim() === "";
  const originNeedsHeadersReplacement =
    originChanged &&
    isWebhook &&
    (initial?.header_names.length ?? 0) > 0 &&
    !clearHeaders &&
    parsedHeaders.headers === undefined;
  const recipients = parseRecipients(recipientsText);
  const recipientsValid =
    recipients.length > 0 &&
    recipients.length <= 20 &&
    recipients.every((r) => EMAIL_SCHEMA.safeParse(r).success);
  const secretTrimmed = secret.trim();
  const secretValid =
    clearSecret || (secretTrimmed.length <= 512 && !/[\r\n\0]/.test(secretTrimmed));
  const nameInvalid = (nameTouched || name !== "") && !nameValid;
  const recipientsInvalid = (recipientsTouched || recipientsText !== "") && !recipientsValid;
  const urlInvalid = (urlTrimmed !== "" || urlTouched) && !urlValid;
  const headersInvalid = parsedHeaders.invalidLines.length > 0 || parsedHeaders.tooMany;
  const valid =
    nameValid &&
    secretValid &&
    !headersInvalid &&
    !originNeedsSecretRotation &&
    !originNeedsHeadersReplacement &&
    (isEmail ? recipientsValid : urlValid);

  const handleChannelTypeChange = (next: AlertChannelType) => {
    setChannelType(next);
    setUrlTouched(false);
    setRecipientsTouched(false);
    if (next === "email") {
      setUrl("");
      setSecret("");
      setClearSecret(false);
      setHeadersText("");
      setClearHeaders(false);
    } else {
      setRecipientsText("");
      if (next === "slack") {
        setSecret("");
        setClearSecret(false);
      }
      if (next !== "webhook") {
        setHeadersText("");
        setClearHeaders(false);
      }
    }
  };

  const save = useApiMutation({
    mutationFn: () => {
      const headersPayload = isWebhook ? (clearHeaders ? {} : parsedHeaders.headers) : undefined;
      const config: components["schemas"]["AlertChannelConfigInput"] = isEmail
        ? { recipients: parseRecipients(recipientsText) }
        : {
            ...(urlTrimmed ? { url: urlTrimmed } : {}),
            ...(clearSecret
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
          clearSecret ||
          headersPayload !== undefined;
        return api.tenants.updateAlertChannel({
          path: { channel: initial.id },
          headers: tenantHeaders,
          body: {
            name: name.trim(),
            enabled,
            events,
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
          events,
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
  const dirty =
    name !== (initial?.name ?? "") ||
    channelType !== (initial?.channel_type ?? "webhook") ||
    enabled !== (initial?.enabled ?? true) ||
    url !== "" ||
    secret !== "" ||
    clearSecret ||
    headersText !== "" ||
    clearHeaders ||
    recipientsText !== (initial?.recipients ?? []).join(", ") ||
    JSON.stringify(events) !== JSON.stringify(initial?.events ?? []);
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
                    <FieldDescription>{t("settings:alerts.urlKeepHint")}</FieldDescription>
                  ) : null}
                </Field>
                {originNeedsSecretRotation || originNeedsHeadersReplacement ? (
                  <Alert>
                    <AlertDescription>{t("settings:alerts.originChangeNotice")}</AlertDescription>
                  </Alert>
                ) : null}
                {channelType !== "slack" ? (
                  <Field>
                    <FieldLabel htmlFor="alert-secret">{t("settings:alerts.secret")}</FieldLabel>
                    <Input
                      id="alert-secret"
                      type="password"
                      maxLength={512}
                      className="font-mono"
                      disabled={clearSecret}
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                    />
                    {initial ? (
                      <FieldDescription>{t("settings:alerts.secretKeepHint")}</FieldDescription>
                    ) : null}
                    {initial?.has_secret ? (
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
                  <Field data-invalid={headersInvalid}>
                    <FieldLabel htmlFor="alert-headers">{t("settings:alerts.headers")}</FieldLabel>
                    {initial && initial.header_names.length > 0 ? (
                      <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                        <span>{t("settings:otlp.existingHeaders")}</span>
                        {initial.header_names.map((h) => (
                          <Badge key={h} variant="secondary" className="font-mono text-[10px]">
                            {h}
                          </Badge>
                        ))}
                      </div>
                    ) : null}
                    <Textarea
                      id="alert-headers"
                      rows={3}
                      className="font-mono text-xs"
                      aria-invalid={headersInvalid}
                      placeholder="Authorization: Bearer ..."
                      disabled={clearHeaders}
                      value={headersText}
                      onChange={(e) => setHeadersText(e.target.value)}
                    />
                    {headersInvalid ? (
                      <FieldError>
                        {parsedHeaders.tooMany
                          ? t("settings:alerts.headersTooMany")
                          : t("settings:alerts.headersInvalid", {
                              lines: parsedHeaders.invalidLines.join(", "),
                            })}
                      </FieldError>
                    ) : (
                      <FieldDescription>
                        {initial && initial.header_names.length > 0
                          ? t("settings:otlp.headersReplaceWarning")
                          : t("settings:alerts.headersHelp")}
                      </FieldDescription>
                    )}
                    {initial && initial.header_names.length > 0 ? (
                      <label className="mt-1 flex items-center gap-2 text-xs">
                        <Checkbox
                          checked={clearHeaders}
                          onCheckedChange={(c) => {
                            const next = Boolean(c);
                            setClearHeaders(next);
                            if (next) setHeadersText("");
                          }}
                        />
                        <span>{t("settings:otlp.clearHeaders")}</span>
                      </label>
                    ) : null}
                  </Field>
                ) : null}
              </>
            )}
            <Field>
              <FieldLabel>{t("settings:alerts.events")}</FieldLabel>
              <div className="grid gap-2 sm:grid-cols-2">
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
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
