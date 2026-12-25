import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchPicker } from "~/components/SearchPicker";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { meKeys } from "~/features/auth/api";
import { platformKeys, plansQuery, systemSettingsQuery } from "~/features/platform/api";
import { suggestSlug } from "~/features/projects/slug";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { getTimeZones, isKnownTimeZone } from "~/lib/timezones";
import { TENANT_SLUG } from "~/features/auth/signup";

type Result = components["schemas"]["CreateTenantResponse"];
const DEFAULT_TENANT_TIMEZONE = "Asia/Shanghai";
const ADMIN_EMAIL_SCHEMA = z.email().max(254);
const EMPTY_ZONES: readonly string[] = [];
type CreateTenantDialogProps = { onClose: () => void };

export function CreateTenantDialog({ onClose }: CreateTenantDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const plans = useQuery(plansQuery());
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [slugTouched, setSlugTouched] = useState(false);
  const [plan, setPlan] = useState<string | undefined>();
  const settings = useQuery(systemSettingsQuery());
  const [locale, setLocale] = useState<"zh-CN" | "en-US" | undefined>();
  const [zone, setZone] = useState<string | undefined>();
  const [tzLoaded, setTzLoaded] = useState(false);
  const [zoneSearch, setZoneSearch] = useState("");
  const zoneLabel = useTimeZoneLabel();
  const timeZoneOptions = useTimeZoneOptions(tzLoaded ? getTimeZones() : EMPTY_ZONES, {
    enabled: tzLoaded,
  });
  const effectiveLocale = locale ?? settings.data?.default_locale ?? "zh-CN";
  const effectiveZone = zone ?? settings.data?.default_timezone ?? DEFAULT_TENANT_TIMEZONE;
  const effectiveTimeZoneOptions = tzLoaded
    ? isKnownTimeZone(effectiveZone)
      ? timeZoneOptions
      : [{ value: effectiveZone, label: zoneLabel(effectiveZone) }, ...timeZoneOptions]
    : [{ value: effectiveZone, label: zoneLabel(effectiveZone) }];
  const zoneNeedle = zoneSearch.trim().toLowerCase();
  const filteredTimeZoneOptions = zoneNeedle
    ? effectiveTimeZoneOptions.filter(
        (o) =>
          o.label.toLowerCase().includes(zoneNeedle) || o.value.toLowerCase().includes(zoneNeedle),
      )
    : effectiveTimeZoneOptions;
  const selectedTimeZoneOption = effectiveTimeZoneOptions.find(
    (o) => o.value === effectiveZone,
  ) ?? {
    value: effectiveZone,
    label: zoneLabel(effectiveZone),
  };
  const [email, setEmail] = useState("");
  const [adminName, setAdminName] = useState("");
  const [result, setResult] = useState<Result | null>(null);
  const [error, setError] = useState<unknown>(null);
  const emailValid = ADMIN_EMAIL_SCHEMA.safeParse(email.trim()).success;
  const valid =
    name.trim() !== "" &&
    name.trim().length <= 100 &&
    adminName.trim().length <= 100 &&
    TENANT_SLUG.test(slug) &&
    emailValid;
  const create = useApiMutation({
    mutationFn: () =>
      api.tenants.create({
        body: {
          name: name.trim(),
          slug,
          plan_id: plan,
          default_locale: effectiveLocale,
          default_timezone: effectiveZone,
          admin: { email: email.trim(), name: adminName.trim() || undefined },
        },
      }),
    invalidate: [platformKeys.tenants(), platformKeys.overviewAll(), meKeys.me()],
    success: t("platform:tenants.created"),
    onSuccess: (r) => {
      if (r.admin.initial_password) setResult(r);
      else onClose();
    },
    toastError: false,
  });
  const defaultPlan = plans.data?.items.find((p) => p.is_default);
  const dirty =
    result === null &&
    (name !== "" || slug !== "" || email !== "" || adminName !== "" || plan !== undefined);
  const guard = useDirtyGuard({ dirty, blocked: create.isPending, onClose });
  return (
    <Dialog
      open
      disablePointerDismissal={result !== null}
      onOpenChange={(open, details) => {
        if (!open && result !== null && details?.reason === "outside-press") return;
        guard.onOpenChange(open);
      }}
    >
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:tenants.create")}</DialogTitle>
        </DialogHeader>
        {result ? (
          <div className="flex flex-col gap-3">
            <Alert>
              <AlertTitle>{t("platform:tenants.passwordTitle")}</AlertTitle>
              <AlertDescription>
                {t("platform:tenants.passwordDescription", { email: result.admin.email })}
              </AlertDescription>
            </Alert>
            <div className="flex gap-2">
              <Input
                readOnly
                value={result.admin.initial_password}
                aria-label={t("platform:tenants.passwordTitle")}
                className="font-mono"
              />
              <CopyButton
                value={result.admin.initial_password ?? ""}
                showLabel
                variant="outline"
                size="sm"
              />
            </div>
            <DialogFooter>
              <Button onClick={onClose}>{t("common:actions.done")}</Button>
            </DialogFooter>
          </div>
        ) : (
          <>
            <FieldGroup>
              {error ? <ErrorAlert error={error} /> : null}
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="tenant-create-name">{t("platform:tenants.name")}</FieldLabel>
                  <Input
                    id="tenant-create-name"
                    autoFocus
                    maxLength={100}
                    value={name}
                    onChange={(e) => {
                      setName(e.target.value);
                      if (!slugTouched) setSlug(suggestSlug(e.target.value));
                    }}
                  />
                </Field>
                <Field data-invalid={slug !== "" && !TENANT_SLUG.test(slug)}>
                  <FieldLabel htmlFor="tenant-create-slug">{t("platform:tenants.slug")}</FieldLabel>
                  <Input
                    id="tenant-create-slug"
                    className="font-mono"
                    value={slug}
                    onChange={(e) => {
                      setSlugTouched(true);
                      setSlug(e.target.value.trim());
                    }}
                  />
                </Field>
              </div>
              <FieldDescription>{t("platform:tenants.slugHelp")}</FieldDescription>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel>{t("platform:tenants.plan")}</FieldLabel>
                  <OptionSelect
                    label={t("platform:tenants.plan")}
                    value={plan ?? defaultPlan?.id}
                    options={(plans.data?.items ?? []).map((p) => ({ value: p.id, label: p.name }))}
                    onChange={setPlan}
                  />
                </Field>
                <Field>
                  <FieldLabel>{t("platform:tenants.locale")}</FieldLabel>
                  <OptionSelect
                    label={t("platform:tenants.locale")}
                    value={effectiveLocale}
                    options={LOCALES.map((l) => ({ value: l, label: t(`common:locales.${l}`) }))}
                    onChange={(v) => setLocale(v as "zh-CN" | "en-US")}
                  />
                </Field>
                <Field className="sm:col-span-2">
                  <FieldLabel>{t("platform:tenants.timezone")}</FieldLabel>
                  <SearchPicker
                    label={t("platform:tenants.timezone")}
                    placeholder={t("platform:tenants.timezone")}
                    searchPlaceholder={t("common:search.placeholderTimeZone")}
                    value={selectedTimeZoneOption}
                    options={filteredTimeZoneOptions}
                    search={zoneSearch}
                    onSearchChange={setZoneSearch}
                    onOpenChange={(next) => {
                      if (next) setTzLoaded(true);
                    }}
                    onChange={(o) => {
                      setZoneSearch("");
                      setZone(o.value);
                    }}
                    emptyText={t("common:search.noTimeZones")}
                  />
                </Field>
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field data-invalid={email !== "" && !emailValid}>
                  <FieldLabel htmlFor="tenant-create-email">
                    {t("platform:tenants.adminEmail")}
                  </FieldLabel>
                  <Input
                    id="tenant-create-email"
                    type="email"
                    maxLength={254}
                    aria-invalid={email !== "" && !emailValid}
                    value={email}
                    onChange={(e) => setEmail(e.target.value)}
                  />
                  {email !== "" && !emailValid ? (
                    <FieldError>{t("platform:tenants.adminEmailInvalid")}</FieldError>
                  ) : null}
                </Field>
                <Field>
                  <FieldLabel htmlFor="tenant-create-admin">
                    {t("platform:tenants.adminName")}
                  </FieldLabel>
                  <Input
                    id="tenant-create-admin"
                    maxLength={100}
                    value={adminName}
                    onChange={(e) => setAdminName(e.target.value)}
                  />
                </Field>
              </div>
              <FieldDescription>{t("platform:tenants.adminHelp")}</FieldDescription>
            </FieldGroup>
            <DialogFooter>
              <Button variant="outline" disabled={create.isPending} onClick={guard.requestClose}>
                {t("common:actions.cancel")}
              </Button>
              <Button
                disabled={!valid || create.isPending}
                onClick={() => {
                  setError(null);
                  create.mutate(undefined, { onError: setError });
                }}
              >
                {create.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.create")}
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
