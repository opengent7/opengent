import type { components } from "@opengent/sdk";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { LocaleTimeZoneFields } from "~/components/LocaleTimeZoneFields";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { meKeys } from "~/features/auth/api";
import { platformKeys } from "~/features/platform/api";
import { maintenanceWindowSchema } from "~/features/settings/schema";
import { useMe } from "~/features/shell/context";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { setCurrentTimeZone } from "~/lib/format";

type Tenant = components["schemas"]["Tenant"];
type MaintenanceWindow = components["schemas"]["MaintenanceWindow"];

type GeneralCardProps = {
  tenant: Tenant;
  onDirtyChange?: (dirty: boolean) => void;
};

type DurationMode = "60" | "120" | "240" | "custom";
const DURATION_PRESETS: readonly DurationMode[] = ["60", "120", "240", "custom"];

function initialDurationMode(minutes: number): DurationMode {
  if (minutes === 60) return "60";
  if (minutes === 120) return "120";
  if (minutes === 240) return "240";
  return "custom";
}

function computeEndTime(
  start: string,
  durationMinutes: number,
): { end: string; nextDay: boolean } | null {
  const match = /^([01]\d|2[0-3]):([0-5]\d)$/.exec(start);
  if (
    !match ||
    !Number.isInteger(durationMinutes) ||
    durationMinutes < 30 ||
    durationMinutes > 720
  ) {
    return null;
  }
  const total = Number(match[1]) * 60 + Number(match[2]) + durationMinutes;
  const nextDay = total >= 1440;
  const wrapped = total % 1440;
  const hh = String(Math.floor(wrapped / 60)).padStart(2, "0");
  const mm = String(wrapped % 60).padStart(2, "0");
  return { end: `${hh}:${mm}`, nextDay };
}

function canonicalWindow(w: MaintenanceWindow | null | undefined): string {
  if (!w) return "null";
  return JSON.stringify({
    days: [...w.days].sort((a, b) => a - b),
    start: w.start,
    duration_minutes: w.duration_minutes,
  });
}

export function GeneralCard({ tenant, onDirtyChange }: GeneralCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const me = useMe();
  const [name, setName] = useState(tenant.name);
  const [locale, setLocale] = useState<string>(tenant.default_locale);
  const [zone, setZone] = useState(tenant.default_timezone);

  const initialWindow = tenant.maintenance_window;
  const [maintenanceEnabled, setMaintenanceEnabled] = useState(Boolean(initialWindow));
  const [days, setDays] = useState<number[]>(() => [...(initialWindow?.days ?? [])]);
  const [start, setStart] = useState(initialWindow?.start ?? "02:00");
  const [durationMinutes, setDurationMinutes] = useState<number>(
    initialWindow?.duration_minutes ?? 60,
  );
  const [durationMode, setDurationMode] = useState<DurationMode>(() =>
    initialDurationMode(initialWindow?.duration_minutes ?? 60),
  );

  const nameTrimmed = name.trim();
  const nameInvalid = nameTrimmed === "";

  const currentWindow: MaintenanceWindow | null = maintenanceEnabled
    ? {
        days: [...days].sort((a, b) => a - b),
        start,
        duration_minutes: durationMinutes,
      }
    : null;
  const daysInvalid = maintenanceEnabled && days.length === 0;
  const startInvalid = maintenanceEnabled && !/^([01]\d|2[0-3]):[0-5]\d$/.test(start);
  const durationInvalid =
    maintenanceEnabled &&
    (!Number.isInteger(durationMinutes) || durationMinutes < 30 || durationMinutes > 720);
  const maintenanceValid =
    !maintenanceEnabled || maintenanceWindowSchema.safeParse(currentWindow).success;

  const generalDirty =
    name !== tenant.name || locale !== tenant.default_locale || zone !== tenant.default_timezone;
  const maintenanceDirty = canonicalWindow(currentWindow) !== canonicalWindow(initialWindow);
  const dirty = generalDirty || maintenanceDirty;

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const endTimePreview = maintenanceEnabled ? computeEndTime(start, durationMinutes) : null;

  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.update({
        path: { tenant: tenant.slug },
        body: {
          name: nameTrimmed,
          default_locale: locale as "zh-CN" | "en-US",
          default_timezone: zone,
          ...(maintenanceDirty ? { maintenance_window: currentWindow } : {}),
        },
      }),
    invalidate: [tenantKeys.detail(tenant.slug), meKeys.me(), platformKeys.tenants()],
    success: t("settings:saved"),
    toastError: false,
    onSuccess: () => setCurrentTimeZone(me.user.timezone, zone),
  });

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:general.title")}</CardTitle>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {save.error ? <ErrorAlert error={save.error} /> : null}
          <div className="grid gap-4 sm:grid-cols-2">
            <Field data-invalid={nameInvalid || undefined}>
              <FieldLabel htmlFor="tenant-name">{t("settings:general.name")}</FieldLabel>
              <Input
                id="tenant-name"
                maxLength={100}
                aria-invalid={nameInvalid || undefined}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
              {nameInvalid ? <FieldError>{t("settings:general.nameRequired")}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="tenant-slug">{t("settings:general.slug")}</FieldLabel>
              <div className="flex items-center gap-1.5">
                <Input id="tenant-slug" value={tenant.slug} readOnly className="font-mono" />
                <CopyButton value={tenant.slug} label={t("settings:general.slug")} size="icon-sm" />
              </div>
              <FieldDescription>{t("settings:general.slugHelp")}</FieldDescription>
            </Field>
          </div>
          <LocaleTimeZoneFields
            locale={locale}
            onLocaleChange={setLocale}
            timeZone={zone}
            onTimeZoneChange={setZone}
          />

          <div className="flex flex-col gap-4 border-t pt-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-col gap-0.5">
                <span className="text-sm font-medium text-foreground">
                  {t("settings:maintenance.title")}
                </span>
                <span className="text-xs text-muted-foreground">
                  {t("settings:maintenance.description")}
                </span>
              </div>
              <span className="font-mono text-xs text-muted-foreground">{zone}</span>
            </div>

            <Field orientation="horizontal">
              <Switch
                id="maintenance-enabled"
                checked={maintenanceEnabled}
                onCheckedChange={setMaintenanceEnabled}
              />
              <FieldLabel htmlFor="maintenance-enabled">
                {t("settings:maintenance.enabled")}
              </FieldLabel>
            </Field>

            {maintenanceEnabled ? (
              <>
                <FieldSet>
                  <FieldLegend variant="label">{t("settings:maintenance.days")}</FieldLegend>
                  <ToggleGroup
                    multiple
                    variant="outline"
                    size="sm"
                    className="flex-wrap"
                    value={days.map(String)}
                    aria-label={t("settings:maintenance.days")}
                    onValueChange={(v) => setDays(v.map(Number))}
                  >
                    {([0, 1, 2, 3, 4, 5, 6] as const).map((day) => (
                      <ToggleGroupItem key={day} value={String(day)}>
                        {t(`settings:maintenance.weekdays.${day}`)}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                  {daysInvalid ? (
                    <FieldError>{t("settings:maintenance.invalidDays")}</FieldError>
                  ) : null}
                </FieldSet>

                <div className="grid gap-4 sm:grid-cols-2">
                  <Field data-invalid={startInvalid || undefined}>
                    <FieldLabel htmlFor="maintenance-start">
                      {t("settings:maintenance.start")}
                    </FieldLabel>
                    <Input
                      id="maintenance-start"
                      type="time"
                      aria-invalid={startInvalid || undefined}
                      value={start}
                      onChange={(e) => setStart(e.target.value)}
                    />
                    {startInvalid ? (
                      <FieldError>{t("settings:maintenance.invalidStart")}</FieldError>
                    ) : null}
                  </Field>

                  <Field data-invalid={durationInvalid || undefined}>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel>{t("settings:maintenance.duration")}</FieldLabel>
                      <HelpTip content={t("settings:maintenance.durationHelp")} />
                    </div>
                    <ToggleGroup
                      variant="outline"
                      size="sm"
                      className="flex-wrap"
                      aria-label={t("settings:maintenance.duration")}
                      value={[durationMode]}
                      onValueChange={(v) => {
                        const next = v[0] as DurationMode | undefined;
                        if (!next) return;
                        setDurationMode(next);
                        if (next !== "custom") {
                          setDurationMinutes(Number(next));
                        }
                      }}
                    >
                      {DURATION_PRESETS.map((preset) => (
                        <ToggleGroupItem key={preset} value={preset}>
                          {t(`settings:maintenance.durationPresets.${preset}`)}
                        </ToggleGroupItem>
                      ))}
                    </ToggleGroup>
                    {durationMode === "custom" ? (
                      <Input
                        id="maintenance-duration"
                        type="number"
                        min={30}
                        max={720}
                        step={1}
                        className="w-32 tabular-nums"
                        aria-label={t("settings:maintenance.duration")}
                        aria-invalid={durationInvalid || undefined}
                        value={Number.isFinite(durationMinutes) ? durationMinutes : ""}
                        onChange={(e) =>
                          setDurationMinutes(
                            e.target.value.trim() === "" ? Number.NaN : Number(e.target.value),
                          )
                        }
                      />
                    ) : null}
                    {durationInvalid ? (
                      <FieldError>{t("settings:maintenance.invalidDuration")}</FieldError>
                    ) : null}
                  </Field>
                </div>

                {endTimePreview ? (
                  <p
                    className="text-xs text-muted-foreground"
                    data-testid="maintenance-window-preview"
                  >
                    {endTimePreview.nextDay
                      ? t("settings:maintenance.endTimePreviewNextDay", {
                          start,
                          end: endTimePreview.end,
                          tz: zone,
                        })
                      : t("settings:maintenance.endTimePreview", {
                          start,
                          end: endTimePreview.end,
                          tz: zone,
                        })}
                  </p>
                ) : null}
              </>
            ) : null}
          </div>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || nameInvalid || !maintenanceValid || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
