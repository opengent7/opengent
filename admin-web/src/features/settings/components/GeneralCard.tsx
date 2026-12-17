import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { SearchPicker } from "~/components/SearchPicker";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { meKeys } from "~/features/auth/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
import { useMe } from "~/features/shell/context";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { setCurrentTimeZone } from "~/lib/format";
import { TIME_ZONES } from "~/lib/timezones";

type Tenant = components["schemas"]["Tenant"];
type GeneralCardProps = { tenant: Tenant };

export function GeneralCard({ tenant }: GeneralCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const me = useMe();
  const [name, setName] = useState(tenant.name);
  const [locale, setLocale] = useState<string>(tenant.default_locale);
  const [zone, setZone] = useState(tenant.default_timezone);
  const [zoneSearch, setZoneSearch] = useState("");
  const timeZoneOptions = useTimeZoneOptions(TIME_ZONES);
  const zoneNeedle = zoneSearch.trim().toLowerCase();
  const filteredZoneOptions = zoneNeedle
    ? timeZoneOptions.filter(
        (o) =>
          o.label.toLowerCase().includes(zoneNeedle) || o.value.toLowerCase().includes(zoneNeedle),
      )
    : timeZoneOptions;
  const selectedZoneOption =
    timeZoneOptions.find((o) => o.value === zone) ?? (zone ? { value: zone, label: zone } : null);
  const dirty =
    name !== tenant.name || locale !== tenant.default_locale || zone !== tenant.default_timezone;
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.update({
        path: { tenant: tenant.slug },
        body: {
          name: name.trim(),
          default_locale: locale as "zh-CN" | "en-US",
          default_timezone: zone,
        },
      }),
    invalidate: [tenantKeys.detail(tenant.slug), meKeys.me(), platformKeys.tenants()],
    success: t("settings:saved"),
    onSuccess: () => setCurrentTimeZone(me.user.timezone, zone),
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:general.title")}</CardTitle>
        <CardDescription>{t("settings:general.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field data-invalid={name.trim() === ""}>
            <FieldLabel htmlFor="tenant-name">{t("settings:general.name")}</FieldLabel>
            <Input
              id="tenant-name"
              maxLength={100}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="tenant-slug">{t("settings:general.slug")}</FieldLabel>
            <Input id="tenant-slug" value={tenant.slug} readOnly className="font-mono" />
            <FieldDescription>{t("settings:general.slugHelp")}</FieldDescription>
          </Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel>{t("settings:general.locale")}</FieldLabel>
              <OptionSelect
                label={t("settings:general.locale")}
                value={locale}
                options={LOCALES.map((l) => ({ value: l, label: t(`common:locales.${l}`) }))}
                onChange={setLocale}
              />
            </Field>
            <Field>
              <FieldLabel>{t("settings:general.timezone")}</FieldLabel>
              <SearchPicker
                label={t("settings:general.timezone")}
                placeholder={t("settings:general.timezone")}
                searchPlaceholder={t("common:search.placeholderTimeZone")}
                value={selectedZoneOption}
                options={filteredZoneOptions}
                search={zoneSearch}
                onSearchChange={setZoneSearch}
                onChange={(o) => {
                  setZoneSearch("");
                  setZone(o.value);
                }}
                emptyText={t("common:search.noTimeZones")}
              />
            </Field>
          </div>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || name.trim() === "" || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
