import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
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
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { ProjectCheckboxList } from "~/features/projects/components/ProjectCheckboxList";
import { serviceAccountKeys } from "~/features/service-accounts/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Account = components["schemas"]["ServiceAccount"];
type Project = components["schemas"]["Project"];

const EMPTY_PROJECTS: readonly Project[] = [];
const selectableProjectsCache = new WeakMap<
  readonly Project[],
  { assignedKey: string; items: readonly Project[] }
>();

function getSelectableProjects(
  items: readonly Project[] | undefined,
  assignedIds: readonly string[] | undefined,
): readonly Project[] {
  if (!items || items.length === 0) return EMPTY_PROJECTS;
  const assignedKey = assignedIds && assignedIds.length > 0 ? assignedIds.join("\u0000") : "";
  const cached = selectableProjectsCache.get(items);
  if (cached && cached.assignedKey === assignedKey) return cached.items;
  const assignedSet = assignedKey ? new Set(assignedIds) : null;
  const filtered = items.filter((p) => p.status !== "archived" || Boolean(assignedSet?.has(p.id)));
  selectableProjectsCache.set(items, { assignedKey, items: filtered });
  return filtered;
}
type ServiceAccountDialogProps = {
  tenant: string;
  account?: Account;
  onClose: () => void;
  onSaved: (account: Account) => void;
};
const ROLES = ["tenant_admin", "project_admin", "project_member"] as const;
const SCOPES = ["read", "write"] as const;

export function ServiceAccountDialog({
  tenant,
  account,
  onClose,
  onSaved,
}: ServiceAccountDialogProps) {
  const { t } = useTranslation(["serviceAccounts", "common"]);
  const schema = z
    .object({
      name: z
        .string()
        .trim()
        .min(1, t("serviceAccounts:validation.name"))
        .max(100, t("serviceAccounts:validation.name")),
      description: z.string().max(500, t("serviceAccounts:validation.description")),
      role: z.enum(ROLES),
      project_ids: z.array(z.string()).max(100, t("serviceAccounts:validation.maxProjects")),
      scopes: z.array(z.enum(SCOPES)).min(1, t("serviceAccounts:validation.scopes")),
    })
    .superRefine((values, ctx) => {
      if (values.role !== "tenant_admin" && values.project_ids.length === 0) {
        ctx.addIssue({
          code: "custom",
          path: ["project_ids"],
          message: t("serviceAccounts:validation.projects"),
        });
      }
    });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: account?.name ?? "",
      description: account?.description ?? "",
      role: account?.role ?? "tenant_admin",
      project_ids: account?.project_ids ?? [],
      scopes: account?.scopes ?? ["read"],
    },
  });
  const role = useWatch({ control: form.control, name: "role" });
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: role !== "tenant_admin",
  });
  const { errors, isDirty } = form.formState;
  const selectableProjects = getSelectableProjects(projects.data, account?.project_ids);
  const save = useApiMutation({
    mutationFn: (values: Values) => {
      const body = {
        ...values,
        project_ids: values.role === "tenant_admin" ? [] : values.project_ids,
      };
      const headers = { "X-OpenGent-Tenant": tenant };
      return account
        ? api.serviceAccounts.update({ path: { service_account: account.id }, headers, body })
        : api.serviceAccounts.create({ headers, body });
    },
    invalidate: [
      serviceAccountKeys.list(tenant),
      ...(account ? [serviceAccountKeys.detail(tenant, account.id)] : []),
    ],
    success: t("serviceAccounts:saved"),
    onSuccess: (result) => {
      onSaved(result);
      onClose();
    },
    toastError: false,
  });
  const guard = useDirtyGuard({ dirty: isDirty, blocked: save.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t(account ? "serviceAccounts:edit" : "serviceAccounts:create")}
          </DialogTitle>
        </DialogHeader>
        <form noValidate onSubmit={form.handleSubmit((values) => save.mutate(values))}>
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor="sa-name">{t("serviceAccounts:fields.name")}</FieldLabel>
              <Input
                id="sa-name"
                autoFocus
                aria-invalid={Boolean(errors.name)}
                {...form.register("name")}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            <Field data-invalid={Boolean(errors.description)}>
              <FieldLabel htmlFor="sa-description">
                {t("serviceAccounts:fields.description")}
              </FieldLabel>
              <Textarea
                id="sa-description"
                aria-invalid={Boolean(errors.description)}
                {...form.register("description")}
              />
              <FieldError errors={[errors.description]} />
            </Field>
            <Field>
              <FieldLabel htmlFor="sa-role">{t("serviceAccounts:fields.role")}</FieldLabel>
              <Controller
                control={form.control}
                name="role"
                render={({ field }) => (
                  <Select
                    value={field.value}
                    onValueChange={(value) => value && field.onChange(value)}
                    items={ROLES.map((value) => ({
                      value,
                      label: t(`serviceAccounts:roles.${value}`),
                    }))}
                  >
                    <SelectTrigger id="sa-role" className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {ROLES.map((value) => (
                          <SelectItem key={value} value={value}>
                            {t(`serviceAccounts:roles.${value}`)}
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                )}
              />
            </Field>
            {role !== "tenant_admin" ? (
              <FieldSet data-invalid={Boolean(errors.project_ids)}>
                <FieldLegend variant="label">{t("serviceAccounts:fields.projects")}</FieldLegend>
                <FieldDescription>{t("serviceAccounts:projectsHelp")}</FieldDescription>
                {projects.isPending ? (
                  <Skeleton className="h-16 w-full" />
                ) : projects.error ? (
                  <ErrorAlert error={projects.error} onRetry={() => void projects.refetch()} />
                ) : (
                  <Controller
                    control={form.control}
                    name="project_ids"
                    render={({ field }) => (
                      <ProjectCheckboxList
                        projects={selectableProjects}
                        value={field.value}
                        onChange={field.onChange}
                        idPrefix="sa-project"
                        invalid={Boolean(errors.project_ids)}
                        emptyText={t("serviceAccounts:noProjects")}
                      />
                    )}
                  />
                )}
                <FieldError errors={[errors.project_ids]} />
              </FieldSet>
            ) : null}
            <FieldSet data-invalid={Boolean(errors.scopes)}>
              <FieldLegend variant="label">{t("serviceAccounts:fields.scopes")}</FieldLegend>
              <Controller
                control={form.control}
                name="scopes"
                render={({ field }) => (
                  <div className="flex gap-4">
                    {SCOPES.map((scope) => (
                      <Field key={scope} orientation="horizontal">
                        <Checkbox
                          id={`sa-scope-${scope}`}
                          checked={field.value.includes(scope)}
                          aria-invalid={Boolean(errors.scopes)}
                          onCheckedChange={(checked) =>
                            field.onChange(
                              checked
                                ? [...field.value, scope]
                                : field.value.filter((value) => value !== scope),
                            )
                          }
                        />
                        <FieldLabel htmlFor={`sa-scope-${scope}`}>
                          {t(`serviceAccounts:scopes.${scope}`)}
                        </FieldLabel>
                      </Field>
                    ))}
                  </div>
                )}
              />
              <FieldError errors={[errors.scopes]} />
            </FieldSet>
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button
              type="submit"
              disabled={save.isPending || (role !== "tenant_admin" && !projects.data)}
            >
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t(account ? "common:actions.save" : "serviceAccounts:create")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
