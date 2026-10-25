import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { useMe } from "~/features/shell/context";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { setCurrentTimeZone } from "~/lib/format";
import { TIME_ZONES } from "~/lib/timezones";

type Tenant = components["schemas"]["Tenant"];
type GeneralCardProps = { tenant: Tenant };

/** 基本信息：名称、默认语言与时区（需求文档 §10.2.13）。slug 用于 URL，本版本不可修改。 */
export function GeneralCard({ tenant }: GeneralCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const me = useMe();
  const [name, setName] = useState(tenant.name);
  const [locale, setLocale] = useState<string>(tenant.default_locale);
  const [zone, setZone] = useState(tenant.default_timezone);
  const timeZoneOptions = useTimeZoneOptions(TIME_ZONES);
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
    invalidate: [tenantKeys.detail(tenant.slug), meKeys.me()],
    success: t("settings:saved"),
    onSuccess: () => setCurrentTimeZone(me.user.timezone, zone),
  });
  return (
    <Card className="max-w-2xl">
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
              <OptionSelect
                label={t("settings:general.timezone")}
                value={zone}
                options={timeZoneOptions}
                onChange={setZone}
              />
            </Field>
          </div>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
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
