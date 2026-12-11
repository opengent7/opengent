import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BellIcon,
  PencilIcon,
  PlusIcon,
  SendIcon,
  ShieldCheckIcon,
  Trash2Icon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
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

function parseWebhookHeadersInput(raw: string): {
  headers: Record<string, string> | undefined;
  invalidLines: number[];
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
    if (!k || !v || k.toLowerCase().startsWith("x-opengent-")) {
      invalidLines.push(i + 1);
      continue;
    }
    out[k] = v;
  }
  return {
    headers: Object.keys(out).length > 0 ? out : undefined,
    invalidLines,
  };
}

export function AlertChannelsCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const qc = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const channels = useQuery(alertChannelsQuery(tenant));
  const deliveries = useQuery(alertDeliveriesQuery(tenant));
  const [editing, setEditing] = useState<AlertChannel | "new" | null>(null);
  const [deleting, setDeleting] = useState<AlertChannel | null>(null);
  const [testingIds, setTestingIds] = useState<Set<string>>(() => new Set());

  const remove = useApiMutation({
    mutationFn: (ch: AlertChannel) => api.tenants.deleteAlertChannel({ path: { channel: ch.id } }),
    invalidate: [settingsKeys.alertChannels(tenant), settingsKeys.alertDeliveries(tenant)],
    success: t("settings:alerts.deleted"),
    onSuccess: () => setDeleting(null),
  });

  const testChannel = useMutation({
    mutationFn: (ch: AlertChannel) => api.tenants.testAlertChannel({ path: { channel: ch.id } }),
    onMutate: (ch) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.add(ch.id);
        return next;
      }),
    onSuccess: (res, ch) => {
      void qc.invalidateQueries({ queryKey: settingsKeys.alertDeliveries(tenant) });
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

  const items = channels.data?.items ?? [];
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
                  {items.map((ch) => (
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
          )}

          {deliveryRows.length > 0 ? (
            <div className="flex flex-col gap-2">
              <h4 className="text-xs font-medium text-muted-foreground">
                {t("settings:alerts.deliveriesTitle")}
              </h4>
              <div className="overflow-x-auto rounded-md border">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t("settings:alerts.columns.time")}</TableHead>
                      <TableHead>{t("settings:alerts.columns.event")}</TableHead>
                      <TableHead>{t("settings:alerts.columns.status")}</TableHead>
                      <TableHead>{t("settings:alerts.columns.code")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {deliveryRows.slice(0, 10).map((d) => (
                      <TableRow key={d.id}>
                        <TableCell className="font-mono text-xs text-muted-foreground">
                          {formatDateTime(d.created_at)}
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
            </div>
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
  const [headersText, setHeadersText] = useState("");
  const [clearHeaders, setClearHeaders] = useState(false);
  const [recipientsText, setRecipientsText] = useState((initial?.recipients ?? []).join(", "));
  const [events, setEvents] = useState<AlertEventType[]>(initial?.events ?? []);
  const [error, setError] = useState<unknown>(null);

  const isEmail = channelType === "email";
  const isWebhook = channelType === "webhook";
  const parsedHeaders =
    !isWebhook || clearHeaders
      ? { headers: undefined, invalidLines: [] as number[] }
      : parseWebhookHeadersInput(headersText);
  const urlTrimmed = url.trim();
  const urlValid = initial
    ? urlTrimmed === "" || /^https:\/\/\S+$/.test(urlTrimmed)
    : /^https:\/\/\S+$/.test(urlTrimmed);
  const valid =
    name.trim().length > 0 &&
    parsedHeaders.invalidLines.length === 0 &&
    (isEmail ? parseRecipients(recipientsText).length > 0 : urlValid);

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
      if (initial) {
        const hasConfigChange =
          isEmail ||
          urlTrimmed !== "" ||
          secret.trim() !== "" ||
          clearSecret ||
          headersPayload !== undefined;
        return api.tenants.updateAlertChannel({
          path: { channel: initial.id },
          body: {
            name: name.trim(),
            enabled,
            events,
            ...(hasConfigChange ? { config } : {}),
          },
        });
      }
      return api.tenants.createAlertChannel({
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
              <Field>
                <FieldLabel htmlFor="alert-name">{t("settings:alerts.name")}</FieldLabel>
                <Input id="alert-name" value={name} onChange={(e) => setName(e.target.value)} />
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
                  onChange={(v) => setChannelType(v as AlertChannelType)}
                />
              </Field>
            </div>
            {isEmail ? (
              <Field>
                <FieldLabel htmlFor="alert-recipients">
                  {t("settings:alerts.recipients")}
                </FieldLabel>
                <Textarea
                  id="alert-recipients"
                  rows={3}
                  className="font-mono text-xs"
                  placeholder="ops@example.com, security@example.com"
                  value={recipientsText}
                  onChange={(e) => setRecipientsText(e.target.value)}
                />
              </Field>
            ) : (
              <>
                <Field>
                  <FieldLabel htmlFor="alert-url">{t("settings:alerts.url")}</FieldLabel>
                  <Input
                    id="alert-url"
                    className="font-mono"
                    placeholder="https://hooks.example.com/..."
                    value={url}
                    onChange={(e) => setUrl(e.target.value)}
                  />
                  {urlTrimmed !== "" && !urlValid ? (
                    <p className="text-xs text-destructive">{t("settings:alerts.urlInvalid")}</p>
                  ) : initial ? (
                    <FieldDescription>{t("settings:alerts.urlKeepHint")}</FieldDescription>
                  ) : null}
                </Field>
                {channelType !== "slack" ? (
                  <Field>
                    <FieldLabel htmlFor="alert-secret">{t("settings:alerts.secret")}</FieldLabel>
                    <Input
                      id="alert-secret"
                      type="password"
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
                  <Field>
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
                      placeholder="Authorization: Bearer ..."
                      disabled={clearHeaders}
                      value={headersText}
                      onChange={(e) => setHeadersText(e.target.value)}
                    />
                    {parsedHeaders.invalidLines.length > 0 ? (
                      <p className="text-xs text-destructive">
                        {t("settings:alerts.headersInvalid", {
                          lines: parsedHeaders.invalidLines.join(", "),
                        })}
                      </p>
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
