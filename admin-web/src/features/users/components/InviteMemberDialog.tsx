import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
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
import { projectKeys } from "~/features/projects/api";
import { ProjectCheckboxList } from "~/features/projects/components/ProjectCheckboxList";
import { tenantKeys, tenantProjectsQuery } from "~/features/tenants/api";
import { userKeys } from "~/features/users/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Project = components["schemas"]["Project"];
const EMPTY_PROJECTS: readonly Project[] = [];
const activeProjectsCache = new WeakMap<readonly Project[], readonly Project[]>();

function getActiveProjects(items: readonly Project[] | undefined): readonly Project[] {
  if (!items || items.length === 0) return EMPTY_PROJECTS;
  let cached = activeProjectsCache.get(items);
  if (!cached) {
    cached = items.filter((p) => p.status === "active");
    activeProjectsCache.set(items, cached);
  }
  return cached;
}

const ROLES = ["member", "tenant_admin", "auditor"] as const;

type InviteMemberDialogProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function InviteMemberDialog({ tenant, open, onOpenChange }: InviteMemberDialogProps) {
  const { t } = useTranslation(["users", "projects", "common"]);
  const [showProjects, setShowProjects] = useState(false);
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: open && showProjects,
  });
  const [deliveryFailed, setDeliveryFailed] = useState(false);
  const schema = z.object({
    email: z
      .string()
      .trim()
      .max(254, t("users:invite.invalidEmail"))
      .pipe(z.email(t("users:invite.invalidEmail"))),
    role: z.enum(ROLES),
    project_ids: z.array(z.string()),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { email: "", role: "member", project_ids: [] },
  });
  const invite = useApiMutation({
    mutationFn: (v: Values) => api.members.inviteTenant({ path: { tenant }, body: v }),
    invalidateFilters: (vars, result) => [
      { queryKey: userKeys.members(tenant) },
      { queryKey: userKeys.invitations(tenant) },
      ...(result.status === "joined" && vars.project_ids.length > 0
        ? [
            { queryKey: projectKeys.list(tenant), exact: true },
            { queryKey: tenantKeys.activeProjectWithMemberProbe(tenant), exact: true },
            ...vars.project_ids.flatMap((pid) => [
              { queryKey: projectKeys.detail(tenant, pid), exact: true },
              { queryKey: projectKeys.members(tenant, pid) },
            ]),
          ]
        : []),
    ],
    success: (r) => {
      if (r.status === "invited" && !r.email_sent) return undefined;
      return r.status === "joined" ? t("users:invite.joined") : t("users:invite.invited");
    },
    onSuccess: (r) => {
      if (r.status === "invited" && !r.email_sent) {
        setDeliveryFailed(true);
      } else {
        close(false);
      }
    },
    toastError: false,
  });

  function close(next: boolean) {
    if (!next) {
      form.reset();
      invite.reset();
      setDeliveryFailed(false);
      setShowProjects(false);
    }
    onOpenChange(next);
  }

  const { errors, isDirty } = form.formState;
  const guard = useDirtyGuard({
    dirty: isDirty && !deliveryFailed,
    blocked: invite.isPending,
    onClose: () => close(false),
  });
  const role = useWatch({ control: form.control, name: "role" });
  const selectedProjectIds = useWatch({ control: form.control, name: "project_ids" });
  const activeProjects = getActiveProjects(projects.data);
  return (
    <Dialog open={open} onOpenChange={(next) => (next ? close(true) : guard.onOpenChange(false))}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("users:invite.title")}</DialogTitle>
          <DialogDescription>{t("users:invite.description")}</DialogDescription>
        </DialogHeader>
        {deliveryFailed ? (
          <div className="flex flex-col gap-3">
            <Alert variant="destructive">
              <AlertTitle>{t("users:invite.deliveryFailedTitle")}</AlertTitle>
              <AlertDescription>{t("users:invite.deliveryFailedDescription")}</AlertDescription>
            </Alert>
            <DialogFooter>
              <Button onClick={() => close(false)}>{t("common:actions.done")}</Button>
            </DialogFooter>
          </div>
        ) : (
          <form onSubmit={form.handleSubmit((v) => invite.mutate(v))} noValidate>
            <FieldGroup>
              {invite.error ? <ErrorAlert error={invite.error} /> : null}
              <Field data-invalid={Boolean(errors.email)}>
                <FieldLabel htmlFor="invite-email">{t("users:fields.email")}</FieldLabel>
                <Input
                  id="invite-email"
                  type="email"
                  maxLength={254}
                  autoFocus
                  aria-invalid={Boolean(errors.email)}
                  {...form.register("email")}
                />
                <FieldError errors={[errors.email]} />
              </Field>
              <Field>
                <FieldLabel htmlFor="invite-role">{t("users:fields.role")}</FieldLabel>
                <Controller
                  control={form.control}
                  name="role"
                  render={({ field }) => (
                    <Select
                      value={field.value}
                      onValueChange={(v) => v && field.onChange(v)}
                      items={ROLES.map((r) => ({ value: r, label: t(`users:roles.${r}`) }))}
                    >
                      <SelectTrigger id="invite-role" className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {ROLES.map((r) => (
                            <SelectItem key={r} value={r}>
                              {t(`users:roles.${r}`)}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  )}
                />
                <FieldDescription>{t(`users:roleHelp.${role}`)}</FieldDescription>
              </Field>
              <AdvancedSection
                title={t("users:invite.projects")}
                description={
                  role === "tenant_admin"
                    ? t("users:invite.projectsHelpAdmin")
                    : role === "auditor"
                      ? t("users:invite.projectsHelpAuditor")
                      : t("users:invite.projectsHelp")
                }
                badge={
                  selectedProjectIds.length > 0 ? String(selectedProjectIds.length) : undefined
                }
                open={showProjects}
                onOpenChange={setShowProjects}
                testId="invite-projects-section"
              >
                {projects.isPending ? (
                  <Skeleton className="h-24 w-full" />
                ) : projects.isError ? (
                  <Alert variant="destructive">
                    <AlertTitle>{t("users:invite.projectsLoadFailed")}</AlertTitle>
                    <AlertDescription className="flex flex-col items-start gap-2">
                      {t("users:invite.projectsLoadFailedDescription")}
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        onClick={() => void projects.refetch()}
                      >
                        {t("common:actions.retry")}
                      </Button>
                    </AlertDescription>
                  </Alert>
                ) : activeProjects.length > 0 ? (
                  <Controller
                    control={form.control}
                    name="project_ids"
                    render={({ field }) => (
                      <ProjectCheckboxList
                        projects={activeProjects}
                        value={field.value}
                        onChange={field.onChange}
                        idPrefix="invite-project"
                      />
                    )}
                  />
                ) : (
                  <FieldDescription>{t("projects:scope.none")}</FieldDescription>
                )}
              </AdvancedSection>
              <DialogFooter>
                <Button
                  type="button"
                  variant="outline"
                  disabled={invite.isPending}
                  onClick={guard.requestClose}
                >
                  {t("common:actions.cancel")}
                </Button>
                <Button type="submit" disabled={invite.isPending}>
                  {invite.isPending ? <Spinner data-icon="inline-start" /> : null}
                  {t("users:invite.submit")}
                </Button>
              </DialogFooter>
            </FieldGroup>
          </form>
        )}
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
