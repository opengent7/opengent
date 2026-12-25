import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { LocaleTimeZoneFields } from "~/components/LocaleTimeZoneFields";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { meKeys } from "~/features/auth/api";
import { platformKeys } from "~/features/platform/api";
import { useMe } from "~/features/shell/context";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { setCurrentTimeZone } from "~/lib/format";

type Tenant = components["schemas"]["Tenant"];
type GeneralCardProps = { tenant: Tenant };

export function GeneralCard({ tenant }: GeneralCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const me = useMe();
  const [name, setName] = useState(tenant.name);
  const [locale, setLocale] = useState<string>(tenant.default_locale);
  const [zone, setZone] = useState(tenant.default_timezone);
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
          <LocaleTimeZoneFields
            locale={locale}
            onLocaleChange={setLocale}
            timeZone={zone}
            onTimeZoneChange={setZone}
          />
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
