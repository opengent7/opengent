import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allTenantsQuery,
  platformKeys,
  verificationProjectsQuery,
  verificationUsersQuery,
} from "~/features/platform/api";
import { verificationSettingsSchema } from "~/features/platform/verification";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type PlatformUser = components["schemas"]["PlatformUser"];

function ownerOption(user: PlatformUser | undefined): SearchPickerOption | undefined {
  return user ? { value: user.id, label: `${user.name} (${user.email})` } : undefined;
}

type RuntimeVerificationSettingsCardProps = { settings: components["schemas"]["SystemSettings"] };

export function RuntimeVerificationSettingsCard({
  settings,
}: RuntimeVerificationSettingsCardProps) {
  const { t } = useTranslation(["platform", "common", "settings"]);
  const initial = {
    tenant_id: settings.verification?.tenant_id ?? "",
    project_id: settings.verification?.project_id ?? "",
    owner_id: settings.verification?.owner_id ?? "",
    instance_class: settings.verification?.instance_class ?? "",
  };
  const [value, setValue] = useState(initial);
  const tenants = useQuery(allTenantsQuery());
  const projects = useQuery(verificationProjectsQuery(value.tenant_id));
  const [ownerSearch, setOwnerSearch] = useState("");
  const ownerQuery = useDebouncedValue(ownerSearch.trim());
  const users = useQuery({
    ...verificationUsersQuery(ownerQuery),
    enabled: Boolean(value.tenant_id),
    placeholderData: keepPreviousData,
  });
  const [owner, setOwner] = useState<SearchPickerOption | null>(
    initial.owner_id ? { value: initial.owner_id, label: initial.owner_id } : null,
  );
  const activeTenants = (tenants.data ?? []).filter((x) => x.status === "active");
  const activeProjects = (projects.data ?? []).filter((x) => x.status === "active");
  const activeUsers = (users.data?.items ?? []).filter(
    (x) => x.status === "active" && x.tenants.some((tenant) => tenant.id === value.tenant_id),
  );
  const valid =
    verificationSettingsSchema.safeParse(value).success &&
    activeTenants.some((x) => x.id === value.tenant_id) &&
    activeProjects.some((x) => x.id === value.project_id) &&
    Boolean(value.owner_id);
  const classValid = verificationSettingsSchema.shape.instance_class.safeParse(
    value.instance_class,
  ).success;
  const dirty = JSON.stringify(value) !== JSON.stringify(initial);
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSystemSettings({
        body: {
          branding: settings.branding,
          default_locale: settings.default_locale,
          default_timezone: settings.default_timezone,
          verification: { ...value, instance_class: value.instance_class.trim() || undefined },
        },
      }),
    invalidate: [platformKeys.settings()],
    success: t("settings:saved"),
  });
  const error = save.error ?? tenants.error ?? projects.error ?? users.error;
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("platform:verification.settingsTitle")}</CardTitle>
        <CardDescription>{t("platform:verification.settingsHelp")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          {tenants.isPending ? <Skeleton className="h-12" /> : null}
          <Field>
            <FieldLabel>{t("platform:verification.tenant")}</FieldLabel>
            <OptionSelect
              label={t("platform:verification.tenant")}
              value={value.tenant_id || undefined}
              options={activeTenants.map((x) => ({ value: x.id, label: x.name }))}
              onChange={(tenant_id) => {
                setValue({ ...value, tenant_id, project_id: "", owner_id: "" });
                setOwner(null);
              }}
            />
          </Field>
          <Field>
            <FieldLabel>{t("platform:verification.project")}</FieldLabel>
            <OptionSelect
              label={t("platform:verification.project")}
              value={value.project_id || undefined}
              disabled={!value.tenant_id || projects.isPending}
              options={activeProjects.map((x) => ({ value: x.id, label: x.name }))}
              onChange={(project_id) => setValue({ ...value, project_id })}
            />
          </Field>
          <Field>
            <FieldLabel>{t("platform:verification.owner")}</FieldLabel>
            <SearchPicker
              label={t("platform:verification.owner")}
              placeholder={t("platform:verification.ownerPick")}
              value={
                owner && owner.label === owner.value
                  ? (ownerOption(activeUsers.find((x) => x.id === owner.value)) ?? owner)
                  : owner
              }
              options={activeUsers.map((x) => ownerOption(x)!)}
              search={ownerSearch}
              onSearchChange={setOwnerSearch}
              onChange={(o) => {
                setOwner(o);
                setValue({ ...value, owner_id: o.value });
              }}
              loading={users.isFetching}
              truncated={Boolean(users.data?.next_page_token)}
              emptyText={t("platform:verification.ownerEmpty")}
              disabled={!value.tenant_id}
            />
            <FieldDescription>{t("platform:verification.ownerHelp")}</FieldDescription>
          </Field>
          <Field data-invalid={!classValid}>
            <FieldLabel htmlFor="verification-class">
              {t("platform:verification.instanceClass")}
            </FieldLabel>
            <Input
              id="verification-class"
              value={value.instance_class}
              aria-invalid={!classValid}
              onChange={(event) => setValue({ ...value, instance_class: event.target.value })}
            />
            {!classValid ? (
              <FieldError>{t("platform:verification.invalidClass")}</FieldError>
            ) : null}
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button disabled={!dirty || !valid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
