import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Trash2Icon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  platformKeys,
  useTenantNames,
  verificationInstanceClassesQuery,
  verificationProjectMembersQuery,
  verificationProjectOwnerQuery,
  verificationProjectsQuery,
} from "~/features/platform/api";
import { SettingsCardForm } from "~/features/platform/components/SettingsCardForm";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { verificationSettingsSchema } from "~/features/platform/verification";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type ProjectMember = components["schemas"]["ProjectMember"];

function ownerOption(member: ProjectMember | undefined): SearchPickerOption | undefined {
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
  const hasSavedVerification = Boolean(settings.verification?.tenant_id);
  const [value, setValue] = useState(initial);
  const [confirmClear, setConfirmClear] = useState(false);
  const tenants = useTenantNames([value.tenant_id]);
  const projects = useQuery(verificationProjectsQuery(value.tenant_id));
  const activeProjects = (projects.data ?? []).filter((x) => x.status === "active");
  const effectiveProjectId =
    value.project_id ||
    (value.tenant_id && projects.isSuccess && activeProjects.length === 1
      ? activeProjects[0]!.id
      : "");
  const effectiveValue =
    effectiveProjectId === value.project_id ? value : { ...value, project_id: effectiveProjectId };
  const instanceClasses = useQuery(
    verificationInstanceClassesQuery(effectiveValue.tenant_id, effectiveProjectId || undefined),
  );
  const [ownerSearch, setOwnerSearch] = useState("");
  const ownerQuery = useDebouncedValue(ownerSearch.trim());
  const members = useQuery({
    ...verificationProjectMembersQuery(effectiveValue.tenant_id, effectiveProjectId, ownerQuery),
    placeholderData: keepPreviousData,
  });
  const [owner, setOwner] = useState<SearchPickerOption | null>(
    initial.owner_id ? { value: initial.owner_id, label: initial.owner_id } : null,
  );
  const needsOwnerResolve = Boolean(
    effectiveValue.tenant_id && effectiveProjectId && owner && owner.label === owner.value,
  );
  const resolvedOwner = useQuery({
    ...verificationProjectOwnerQuery(
      effectiveValue.tenant_id,
      effectiveProjectId,
      owner?.value ?? "",
    ),
    enabled: needsOwnerResolve,
  });

  const selectedTenant = tenants.tenant(effectiveValue.tenant_id);
  const noActiveProjects = Boolean(
    effectiveValue.tenant_id && projects.isSuccess && activeProjects.length === 0,
  );
  const projectMembers = members.data?.items ?? [];
  const classValid = verificationSettingsSchema.shape.instance_class.safeParse(
    effectiveValue.instance_class,
  ).success;
  const classAllowed =
    !effectiveValue.instance_class ||
    !instanceClasses.isSuccess ||
    (instanceClasses.data?.items ?? []).some((cls) => cls.key === effectiveValue.instance_class);
  const valid =
    verificationSettingsSchema.safeParse(effectiveValue).success &&
    tenants.tenant(effectiveValue.tenant_id)?.status === "active" &&
    activeProjects.some((x) => x.id === effectiveProjectId) &&
    Boolean(effectiveValue.owner_id) &&
    classAllowed;
  const dirty = JSON.stringify(effectiveValue) !== JSON.stringify(initial);

  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateRuntimeVerificationSettings({
        body: {
          verification: {
            ...effectiveValue,
            instance_class: effectiveValue.instance_class.trim() || undefined,
          },
        },
      }),
    invalidate: [platformKeys.settings()],
    success: t("settings:saved"),
    toastError: false,
  });

  const clear = useApiMutation({
    mutationFn: () =>
      api.platform.updateRuntimeVerificationSettings({
        body: { verification: null },
      }),
    invalidate: [platformKeys.settings()],
    success: t("platform:verification.cleared"),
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
  if (
    effectiveValue.instance_class &&
    !classOptions.some((o) => o.value === effectiveValue.instance_class)
  ) {
    classOptions.push({
      value: effectiveValue.instance_class,
      label: effectiveValue.instance_class,
    });
  }
  const displayOwner =
    owner && owner.label === owner.value
      ? (ownerOption(projectMembers.find((x) => x.user_id === owner.value)) ??
        ownerOption(resolvedOwner.data?.items.find((x) => x.user_id === owner.value)) ??
        owner)
      : owner;

  const handleReset = () => {
    setValue(initial);
    setOwner(initial.owner_id ? { value: initial.owner_id, label: initial.owner_id } : null);
    setOwnerSearch("");
    save.reset();
  };

  return (
    <>
      <SettingsCardForm
        title={t("platform:verification.settingsTitle")}
        action={
          hasSavedVerification ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={save.isPending || clear.isPending}
              onClick={() => {
                clear.reset();
                setConfirmClear(true);
              }}
            >
              <Trash2Icon data-icon="inline-start" />
              {t("platform:verification.clearAction")}
            </Button>
          ) : undefined
        }
        canSave={dirty && valid}
        canReset={dirty}
        saving={save.isPending}
        error={error}
        onSave={() => save.mutate()}
        onReset={handleReset}
      >
        <FieldGroup>
          <Field>
            <FieldLabel>{t("platform:verification.tenant")}</FieldLabel>
            <TenantPicker
              label={t("platform:verification.tenant")}
              placeholder={t("platform:verification.tenantPick")}
              value={effectiveValue.tenant_id || undefined}
              filter={(x) => x.status === "active"}
              onChange={(tenant_id = "") => {
                setValue({
                  ...effectiveValue,
                  tenant_id,
                  project_id: "",
                  owner_id: "",
                  instance_class: "",
                });
                setOwner(null);
                setOwnerSearch("");
              }}
            />
          </Field>
          <Field>
            <FieldLabel>{t("platform:verification.project")}</FieldLabel>
            {effectiveValue.tenant_id && projects.isPending ? (
              <Skeleton className="h-9 w-full" aria-label={t("platform:verification.project")} />
            ) : (
              <OptionSelect
                label={t("platform:verification.project")}
                value={effectiveProjectId || undefined}
                disabled={!effectiveValue.tenant_id || noActiveProjects}
                options={activeProjects.map((x) => ({ value: x.id, label: x.name }))}
                onChange={(project_id) => {
                  setValue({ ...effectiveValue, project_id, owner_id: "", instance_class: "" });
                  setOwner(null);
                  setOwnerSearch("");
                }}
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
              placeholder={
                effectiveProjectId
                  ? t("platform:verification.ownerPick")
                  : t("platform:verification.ownerPickSelectProject")
              }
              value={displayOwner}
              options={projectMembers.map((x) => ownerOption(x)!)}
              search={ownerSearch}
              onSearchChange={setOwnerSearch}
              onChange={(o) => {
                setOwner(o);
                setValue({ ...effectiveValue, owner_id: o.value });
              }}
              loading={members.isFetching}
              truncated={Boolean(members.data?.next_page_token)}
              emptyText={t("platform:verification.ownerEmptyProject")}
              disabled={!effectiveValue.tenant_id || !effectiveProjectId}
            />
          </Field>
          <Field data-invalid={!classValid || !classAllowed}>
            <FieldLabel>{t("platform:verification.instanceClass")}</FieldLabel>
            {effectiveValue.tenant_id && instanceClasses.isPending ? (
              <Skeleton
                className="h-9 w-full"
                aria-label={t("platform:verification.instanceClass")}
              />
            ) : (
              <OptionSelect
                label={t("platform:verification.instanceClass")}
                value={effectiveValue.instance_class || DEFAULT_CLASS}
                disabled={!effectiveValue.tenant_id}
                options={classOptions}
                onChange={(next) =>
                  setValue({
                    ...effectiveValue,
                    instance_class: next === DEFAULT_CLASS ? "" : next,
                  })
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
      <ConfirmDialog
        open={confirmClear}
        onOpenChange={(open) => {
          setConfirmClear(open);
          if (!open) clear.reset();
        }}
        title={t("platform:verification.clearTitle")}
        description={t("platform:verification.clearDescription")}
        error={clear.error ? <ErrorAlert error={clear.error} /> : null}
        confirmLabel={t("platform:verification.clearAction")}
        destructive
        onConfirm={() => clear.mutateAsync()}
      />
    </>
  );
}
