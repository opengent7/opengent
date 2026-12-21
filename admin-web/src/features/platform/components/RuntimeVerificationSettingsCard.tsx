import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  platformKeys,
  verificationInstanceClassesQuery,
  verificationMembersQuery,
  verificationOwnerQuery,
  verificationProjectsQuery,
  useTenantNames,
} from "~/features/platform/api";
import { SettingsCardForm } from "~/features/platform/components/SettingsCardForm";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { verificationSettingsSchema } from "~/features/platform/verification";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type TenantMember = components["schemas"]["TenantMember"];

function ownerOption(member: TenantMember | undefined): SearchPickerOption | undefined {
  return member
    ? {
        value: member.user_id,
        label: member.name ? `${member.name} (${member.email})` : member.email,
      }
    : undefined;
}

const DEFAULT_CLASS = "__default__";

type RuntimeVerificationSettingsCardProps = { settings: components["schemas"]["SystemSettings"] };

export function RuntimeVerificationSettingsCard({
  settings,
}: RuntimeVerificationSettingsCardProps) {
  const { t } = useTranslation(["platform", "settings"]);
  const initial = {
    tenant_id: settings.verification?.tenant_id ?? "",
    project_id: settings.verification?.project_id ?? "",
    owner_id: settings.verification?.owner_id ?? "",
    instance_class: settings.verification?.instance_class ?? "",
  };
  const [value, setValue] = useState(initial);
  const tenants = useTenantNames([value.tenant_id]);
  const projects = useQuery(verificationProjectsQuery(value.tenant_id));
  const instanceClasses = useQuery(
    verificationInstanceClassesQuery(value.tenant_id, value.project_id || undefined),
  );
  const [ownerSearch, setOwnerSearch] = useState("");
  const ownerQuery = useDebouncedValue(ownerSearch.trim());
  const members = useQuery({
    ...verificationMembersQuery(value.tenant_id, ownerQuery),
    placeholderData: keepPreviousData,
  });
  const [owner, setOwner] = useState<SearchPickerOption | null>(
    initial.owner_id ? { value: initial.owner_id, label: initial.owner_id } : null,
  );
  const needsOwnerResolve = Boolean(value.tenant_id && owner && owner.label === owner.value);
  const resolvedOwner = useQuery({
    ...verificationOwnerQuery(value.tenant_id, owner?.value ?? ""),
    enabled: needsOwnerResolve,
  });
  const activeProjects = (projects.data ?? []).filter((x) => x.status === "active");
  const selectedTenant = tenants.tenant(value.tenant_id);
  const noActiveProjects = Boolean(
    value.tenant_id && projects.isSuccess && activeProjects.length === 0,
  );
  const activeMembers = (members.data?.items ?? []).filter((x) => x.status === "active");
  const classValid = verificationSettingsSchema.shape.instance_class.safeParse(
    value.instance_class,
  ).success;
  const classAllowed =
    !value.instance_class ||
    !instanceClasses.isSuccess ||
    (instanceClasses.data?.items ?? []).some((cls) => cls.key === value.instance_class);
  const valid =
    verificationSettingsSchema.safeParse(value).success &&
    tenants.tenant(value.tenant_id)?.status === "active" &&
    activeProjects.some((x) => x.id === value.project_id) &&
    Boolean(value.owner_id) &&
    classAllowed;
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
    toastError: false,
  });
  const error =
    save.error ??
    tenants.query.error ??
    projects.error ??
    members.error ??
    resolvedOwner.error ??
    instanceClasses.error;
  const classOptions = [
    { value: DEFAULT_CLASS, label: t("platform:verification.defaultClass") },
    ...(instanceClasses.data?.items ?? []).map((cls) => ({
      value: cls.key,
      label: `${cls.name} (${cls.key})`,
    })),
  ];
  if (value.instance_class && !classOptions.some((o) => o.value === value.instance_class)) {
    classOptions.push({ value: value.instance_class, label: value.instance_class });
  }
  const displayOwner =
    owner && owner.label === owner.value
      ? (ownerOption(activeMembers.find((x) => x.user_id === owner.value)) ??
        ownerOption(resolvedOwner.data?.items.find((x) => x.user_id === owner.value)) ??
        owner)
      : owner;
  return (
    <SettingsCardForm
      title={t("platform:verification.settingsTitle")}
      canSave={dirty && valid}
      saving={save.isPending}
      onSave={() => save.mutate()}
    >
      <FieldGroup>
        {error ? <ErrorAlert error={error} /> : null}
        <Field>
          <FieldLabel>{t("platform:verification.tenant")}</FieldLabel>
          <TenantPicker
            label={t("platform:verification.tenant")}
            placeholder={t("platform:verification.tenantPick")}
            value={value.tenant_id || undefined}
            filter={(x) => x.status === "active"}
            onChange={(tenant_id = "") => {
              setValue({ ...value, tenant_id, project_id: "", owner_id: "", instance_class: "" });
              setOwner(null);
            }}
          />
        </Field>
        <Field>
          <FieldLabel>{t("platform:verification.project")}</FieldLabel>
          {value.tenant_id && projects.isPending ? (
            <Skeleton className="h-9 w-full" aria-label={t("platform:verification.project")} />
          ) : (
            <OptionSelect
              label={t("platform:verification.project")}
              value={value.project_id || undefined}
              disabled={!value.tenant_id || noActiveProjects}
              options={activeProjects.map((x) => ({ value: x.id, label: x.name }))}
              onChange={(project_id) => setValue({ ...value, project_id, instance_class: "" })}
            />
          )}
          {noActiveProjects ? (
            <Alert>
              <TriangleAlertIcon />
              <AlertTitle>{t("platform:verification.noActiveProjectsTitle")}</AlertTitle>
              <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
                <span>{t("platform:verification.noActiveProjectsDescription")}</span>
                {selectedTenant?.slug ? (
                  <Link
                    to="/t/$tenantSlug/projects"
                    params={{ tenantSlug: selectedTenant.slug }}
                    className="font-medium underline underline-offset-4"
                  >
                    {t("platform:verification.goTenantProjects")}
                  </Link>
                ) : null}
              </AlertDescription>
            </Alert>
          ) : null}
        </Field>
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("platform:verification.owner")}</FieldLabel>
            <HelpTip content={t("platform:verification.ownerHelp")} />
          </div>
          <SearchPicker
            label={t("platform:verification.owner")}
            placeholder={t("platform:verification.ownerPick")}
            value={displayOwner}
            options={activeMembers.map((x) => ownerOption(x)!)}
            search={ownerSearch}
            onSearchChange={setOwnerSearch}
            onChange={(o) => {
              setOwner(o);
              setValue({ ...value, owner_id: o.value });
            }}
            loading={members.isFetching}
            truncated={Boolean(members.data?.next_page_token)}
            emptyText={t("platform:verification.ownerEmpty")}
            disabled={!value.tenant_id}
          />
        </Field>
        <Field data-invalid={!classValid || !classAllowed}>
          <FieldLabel>{t("platform:verification.instanceClass")}</FieldLabel>
          {value.tenant_id && instanceClasses.isPending ? (
            <Skeleton
              className="h-9 w-full"
              aria-label={t("platform:verification.instanceClass")}
            />
          ) : (
            <OptionSelect
              label={t("platform:verification.instanceClass")}
              value={value.instance_class || DEFAULT_CLASS}
              disabled={!value.tenant_id}
              options={classOptions}
              onChange={(next) =>
                setValue({ ...value, instance_class: next === DEFAULT_CLASS ? "" : next })
              }
            />
          )}
          {!classValid ? (
            <FieldError>{t("platform:verification.invalidClass")}</FieldError>
          ) : !classAllowed ? (
            <FieldError>{t("platform:verification.incompatibleClass")}</FieldError>
          ) : null}
        </Field>
      </FieldGroup>
    </SettingsCardForm>
  );
}
