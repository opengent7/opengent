import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { Checkbox } from "~/components/ui/checkbox";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { settingsKeys } from "~/features/settings/api";
import {
  type HeaderRow,
  HeadersEditorField,
  parseHeaderRows,
} from "~/features/settings/components/HeadersEditorField";
import { isValidAlertEmail } from "~/features/settings/schema";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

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

function isValidAlertUrl(raw: string): boolean {
  if (!raw || raw.length > 1024 || /\s/.test(raw) || raw.includes("#")) return false;
  try {
    const u = new URL(raw);
    return u.protocol === "https:" && u.host !== "" && !u.username && !u.password && u.hash === "";
  } catch {
    return false;
  }
}

export type AlertChannelDialogProps = {
  tenant: string;
  initial: AlertChannel | null;
  onClose: () => void;
};

export function AlertChannelDialog({ tenant, initial, onClose }: AlertChannelDialogProps) {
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
  const invalidRecipients = recipients.filter((r) => !isValidAlertEmail(r));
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
