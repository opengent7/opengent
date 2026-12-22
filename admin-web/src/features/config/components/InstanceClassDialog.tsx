import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { configKeys } from "~/features/config/api";
import { sandboxDriversQuery, targetsQuery } from "~/features/machines/api";
import {
  driverFitsResources,
  formatLimits,
  hasLimits,
  sandboxDriverDisplayName,
} from "~/features/machines/sandboxCapabilities";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { SLUG_PATTERN } from "~/features/projects/slug";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type InstanceClass = components["schemas"]["InstanceClass"];
const GiB = 1024 ** 3;
const LEVELS = ["standard", "gvisor", "kata"] as const;
type SandboxLevel = (typeof LEVELS)[number];
const SANDBOX_RANK: Record<SandboxLevel, number> = { standard: 0, gvisor: 1, kata: 2 };
const TARGET_TYPES = ["docker", "kubernetes", "ssh", "sandbox"] as const;

type InstanceClassDialogProps = {
  tenant: string;
  initial: InstanceClass | null;
  minSandboxLevel?: SandboxLevel;
  onClose: () => void;
};

export function InstanceClassDialog({
  tenant,
  initial,
  minSandboxLevel = "standard",
  onClose,
}: InstanceClassDialogProps) {
  const { t, i18n } = useTranslation(["config", "machines", "common"]);
  const [scopeValid, setScopeValid] = useState(true);
  const targets = useQuery(targetsQuery(tenant));
  const minRank = SANDBOX_RANK[minSandboxLevel];
  const schema = z
    .object({
      key: z.string().regex(SLUG_PATTERN, t("config:classes.validation.key")),
      name: z.string().trim().min(1, t("config:validation.required")).max(100),
      cpu: z
        .number({ error: t("config:validation.number") })
        .min(0.25)
        .max(64),
      memory: z
        .number({ error: t("config:validation.number") })
        .min(0.5)
        .max(256),
      disk: z
        .number({ error: t("config:validation.number") })
        .min(1)
        .max(2048),
      sandbox_level: z.enum(LEVELS),
      allowed_target_types: z
        .array(z.enum(TARGET_TYPES))
        .min(1, t("config:classes.validation.targetTypes")),
      allowed_project_ids: z.array(z.string()),
      default: z.boolean(),
    })
    .refine((v) => SANDBOX_RANK[v.sandbox_level] >= minRank, {
      path: ["sandbox_level"],
      message: t("config:classes.validation.belowTenantMin", { level: minSandboxLevel }),
    })
    .refine((v) => !(v.allowed_target_types.includes("docker") && v.sandbox_level === "kata"), {
      path: ["sandbox_level"],
      message: t("config:classes.validation.dockerStandard"),
    })
    .refine((v) => !(v.allowed_target_types.includes("ssh") && v.sandbox_level !== "standard"), {
      path: ["sandbox_level"],
      message: t("config:classes.validation.sshStandard"),
    })
    .refine(
      (v) => !(Boolean(initial?.default) || v.default) || v.allowed_project_ids.length === 0,
      {
        path: ["default"],
        message: t("config:classes.validation.defaultAllProjects"),
      },
    );
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: initial
      ? {
          key: initial.key,
          name: initial.name,
          cpu: initial.cpu_millis / 1000,
          memory: initial.memory_bytes / GiB,
          disk: initial.disk_bytes / GiB,
          sandbox_level: initial.sandbox_level,
          allowed_target_types: initial.allowed_target_types as Values["allowed_target_types"],
          allowed_project_ids: initial.allowed_project_ids,
          default: initial.default,
        }
      : {
          key: "",
          name: "",
          cpu: 2,
          memory: 4,
          disk: 20,
          sandbox_level: minSandboxLevel,
          allowed_target_types: minSandboxLevel === "kata" ? ["kubernetes"] : ["docker"],
          allowed_project_ids: [],
          default: false,
        },
  });
  const save = useApiMutation({
    mutationFn: (v: Values) => {
      const body = {
        key: v.key,
        name: v.name.trim(),
        cpu_millis: Math.round(v.cpu * 1000),
        memory_bytes: Math.round(v.memory * GiB),
        disk_bytes: Math.round(v.disk * GiB),
        sandbox_level: v.sandbox_level,
        allowed_target_types: v.allowed_target_types,
        allowed_project_ids: v.allowed_project_ids,
        default: v.default,
      };
      return initial
        ? api.instanceClasses.update({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { class: initial.id },
            body,
          })
        : api.instanceClasses.create({ headers: { "X-OpenGent-Tenant": tenant }, body });
    },
    invalidate: [configKeys.classes(tenant)],
    success: initial ? t("config:classes.updated") : t("config:classes.created"),
    onSuccess: onClose,
    toastError: false,
  });

  const level = useWatch({ control: form.control, name: "sandbox_level" });
  const allowedTargetTypes = useWatch({ control: form.control, name: "allowed_target_types" });
  const watchedCpu = useWatch({ control: form.control, name: "cpu" });
  const watchedMemory = useWatch({ control: form.control, name: "memory" });
  const watchedDisk = useWatch({ control: form.control, name: "disk" });
  const sandboxAllowed = allowedTargetTypes.includes("sandbox");
  const sandboxDrivers = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: sandboxAllowed,
    retry: false,
  });
  const offeredSandboxDrivers = (sandboxDrivers.data?.items ?? []).filter(
    (d) => d.hosting.length > 0,
  );
  const classResources = {
    cpu_millis: Number.isFinite(watchedCpu) ? Math.round(watchedCpu * 1000) : 0,
    memory_bytes: Number.isFinite(watchedMemory) ? Math.round(watchedMemory * GiB) : 0,
    disk_bytes: Number.isFinite(watchedDisk) ? Math.round(watchedDisk * GiB) : 0,
  };
  const driverName = (d: components["schemas"]["SandboxDriver"]) =>
    sandboxDriverDisplayName(d.driver, offeredSandboxDrivers, (key) =>
      i18n.exists(`machines:sandbox.drivers.${key}`)
        ? t(`machines:sandbox.drivers.${key}` as never)
        : undefined,
    );
  const compatibleSandboxDrivers = offeredSandboxDrivers.filter((d) =>
    driverFitsResources(d.limits, classResources),
  );
  const incompatibleSandboxDrivers = offeredSandboxDrivers.filter(
    (d) => !driverFitsResources(d.limits, classResources),
  );
  const listSep = i18n.language.startsWith("zh") ? "、" : ", ";
  const sshAllowed = allowedTargetTypes.includes("ssh");
  const capable = (targets.data?.items ?? []).filter((x) => {
    if (
      x.status !== "ready" ||
      !allowedTargetTypes.includes(x.type as Values["allowed_target_types"][number])
    ) {
      return false;
    }
    const targetMinRank = SANDBOX_RANK[x.min_sandbox_level ?? "standard"];
    const effectiveRank = Math.max(SANDBOX_RANK[level], targetMinRank);
    if (x.type === "kubernetes") return true;
    if (x.type === "docker") return effectiveRank <= SANDBOX_RANK.gvisor;
    return effectiveRank === SANDBOX_RANK.standard;
  }).length;
  const { errors, isDirty } = form.formState;
  const num = { valueAsNumber: true } as const;
  const guard = useDirtyGuard({ dirty: isDirty, blocked: save.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial ? t("config:classes.edit") : t("config:classes.create")}
          </DialogTitle>
        </DialogHeader>
        <form onSubmit={form.handleSubmit((v) => scopeValid && save.mutate(v))} noValidate>
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <div className="grid grid-cols-2 gap-3">
              <Field data-invalid={Boolean(errors.name)}>
                <FieldLabel htmlFor="class-name">{t("config:classes.fields.name")}</FieldLabel>
                <Input
                  id="class-name"
                  autoFocus
                  aria-invalid={Boolean(errors.name)}
                  {...form.register("name")}
                />
                <FieldError errors={[errors.name]} />
              </Field>
              <Field data-invalid={Boolean(errors.key)}>
                <FieldLabel htmlFor="class-key">{t("config:classes.fields.key")}</FieldLabel>
                <Input
                  id="class-key"
                  className="font-mono"
                  disabled={Boolean(initial)}
                  {...form.register("key")}
                />
                <FieldError errors={[errors.key]} />
              </Field>
            </div>
            <div className="grid grid-cols-3 gap-3">
              <Field data-invalid={Boolean(errors.cpu)}>
                <FieldLabel htmlFor="class-cpu">{t("config:classes.fields.cpu")}</FieldLabel>
                <Input
                  id="class-cpu"
                  type="number"
                  step="0.25"
                  min="0.25"
                  {...form.register("cpu", num)}
                />
                <FieldError errors={[errors.cpu]} />
              </Field>
              <Field data-invalid={Boolean(errors.memory)}>
                <FieldLabel htmlFor="class-memory">{t("config:classes.fields.memory")}</FieldLabel>
                <Input
                  id="class-memory"
                  type="number"
                  step="0.5"
                  min="0.5"
                  {...form.register("memory", num)}
                />
                <FieldError errors={[errors.memory]} />
              </Field>
              <Field data-invalid={Boolean(errors.disk)}>
                <FieldLabel htmlFor="class-disk">{t("config:classes.fields.disk")}</FieldLabel>
                <Input
                  id="class-disk"
                  type="number"
                  step="1"
                  min="1"
                  {...form.register("disk", num)}
                />
                <FieldError errors={[errors.disk]} />
              </Field>
            </div>
            <FieldSet>
              <FieldLegend variant="label">{t("config:classes.fields.targetTypes")}</FieldLegend>
              <Controller
                control={form.control}
                name="allowed_target_types"
                render={({ field }) => (
                  <div className="flex gap-4">
                    {TARGET_TYPES.map((x) => {
                      const blockedByMin =
                        (x === "ssh" && minRank > SANDBOX_RANK.standard) ||
                        (x === "docker" && minRank > SANDBOX_RANK.gvisor);
                      return (
                        <Field key={x} orientation="horizontal" className="w-auto">
                          <Checkbox
                            id={`class-type-${x}`}
                            checked={field.value.includes(x)}
                            disabled={blockedByMin && !field.value.includes(x)}
                            onCheckedChange={(c) => {
                              if (c && x === "ssh") {
                                form.setValue("sandbox_level", "standard", {
                                  shouldValidate: true,
                                });
                              }
                              field.onChange(
                                c ? [...field.value, x] : field.value.filter((y) => y !== x),
                              );
                            }}
                          />
                          <FieldLabel htmlFor={`class-type-${x}`} className="font-normal">
                            {t(`config:targetTypes.${x}`)}
                          </FieldLabel>
                        </Field>
                      );
                    })}
                  </div>
                )}
              />
              <FieldError errors={[errors.allowed_target_types]} />
              {sandboxAllowed && sandboxDrivers.data ? (
                <Alert>
                  <AlertDescription className="flex flex-col gap-1">
                    {offeredSandboxDrivers.length === 0 ? (
                      <span>{t("config:classes.sandboxDriversNone")}</span>
                    ) : (
                      <>
                        {compatibleSandboxDrivers.length > 0 ? (
                          <span>
                            {t("config:classes.sandboxDriversCompatible", {
                              drivers: compatibleSandboxDrivers.map(driverName).join(listSep),
                            })}
                          </span>
                        ) : null}
                        {incompatibleSandboxDrivers.length > 0 ? (
                          <span className="text-muted-foreground">
                            {t("config:classes.sandboxDriversIncompatible", {
                              drivers: incompatibleSandboxDrivers
                                .map((d) =>
                                  hasLimits(d.limits)
                                    ? t("config:classes.sandboxDriverLimitItem", {
                                        name: driverName(d),
                                        limits: formatLimits(d.limits),
                                      })
                                    : driverName(d),
                                )
                                .join(listSep),
                            })}
                          </span>
                        ) : null}
                      </>
                    )}
                  </AlertDescription>
                </Alert>
              ) : null}
            </FieldSet>
            <Field data-invalid={Boolean(errors.sandbox_level)}>
              <FieldLabel>{t("config:classes.fields.sandbox")}</FieldLabel>
              <Controller
                control={form.control}
                name="sandbox_level"
                render={({ field }) => (
                  <ToggleGroup
                    variant="outline"
                    size="sm"
                    aria-label={t("config:classes.fields.sandbox")}
                    value={[field.value]}
                    onValueChange={(v) => v[0] && field.onChange(v[0])}
                  >
                    {LEVELS.map((l) => (
                      <ToggleGroupItem
                        key={l}
                        value={l}
                        className="font-mono"
                        disabled={SANDBOX_RANK[l] < minRank || (sshAllowed && l !== "standard")}
                      >
                        {l}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                )}
              />
              <FieldDescription>
                {t(sshAllowed ? "config:classes.sshSandboxHelp" : "config:classes.sandboxHelp")}
                {minSandboxLevel !== "standard"
                  ? ` ${t("config:classes.tenantMinSandboxHelp", { level: minSandboxLevel })}`
                  : null}
              </FieldDescription>
              <FieldError errors={[errors.sandbox_level]} />
              {level !== "standard" && targets.isError ? (
                <Alert variant="destructive">
                  <AlertDescription className="flex flex-col items-start gap-2">
                    {t("config:classes.targetsLoadFailed")}
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => void targets.refetch()}
                    >
                      {t("common:actions.retry")}
                    </Button>
                  </AlertDescription>
                </Alert>
              ) : level !== "standard" && targets.isPending ? null : level !== "standard" ? (
                <Alert>
                  <AlertDescription>
                    {t("config:classes.capableTargets", { count: capable, level })}
                    {level === "gvisor" && allowedTargetTypes.includes("docker")
                      ? ` ${t("config:classes.dockerGvisorHelp")}`
                      : null}
                    {allowedTargetTypes.includes("sandbox")
                      ? ` ${t("config:classes.sandboxOnlyStandardHelp")}`
                      : null}
                  </AlertDescription>
                </Alert>
              ) : null}
            </Field>
            <Field>
              <FieldLabel>{t("config:classes.fields.projects")}</FieldLabel>
              <Controller
                control={form.control}
                name="allowed_project_ids"
                render={({ field }) => (
                  <ProjectScopePicker
                    tenant={tenant}
                    idPrefix="class-project"
                    label={t("config:classes.fields.projects")}
                    value={field.value}
                    onChange={field.onChange}
                    onValidChange={setScopeValid}
                  />
                )}
              />
            </Field>
            <Field orientation="horizontal" data-invalid={Boolean(errors.default)}>
              <Controller
                control={form.control}
                name="default"
                render={({ field }) => (
                  <Switch
                    id="class-default"
                    checked={field.value}
                    disabled={Boolean(initial?.default)}
                    onCheckedChange={field.onChange}
                  />
                )}
              />
              <FieldLabel htmlFor="class-default">{t("config:classes.fields.default")}</FieldLabel>
            </Field>
            {initial?.default ? (
              <FieldDescription>{t("config:classes.defaultLockedHelp")}</FieldDescription>
            ) : null}
            <FieldError errors={[errors.default]} />
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={save.isPending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={!scopeValid || save.isPending}>
                {save.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.save")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
