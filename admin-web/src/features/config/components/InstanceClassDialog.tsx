import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  Field,
  FieldContent,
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
import { targetsQuery } from "~/features/machines/api";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { SLUG_PATTERN } from "~/features/projects/slug";
import { useApiMutation } from "~/hooks/useApiMutation";

type InstanceClass = components["schemas"]["InstanceClass"];
const GiB = 1024 ** 3;
const LEVELS = ["standard", "gvisor", "kata"] as const;
const TARGET_TYPES = ["docker", "kubernetes", "ssh", "sandbox"] as const;

type InstanceClassDialogProps = {
  tenant: string;
  initial: InstanceClass | null;
  onClose: () => void;
};

/**
 * 新建 / 修改实例规格。取值范围与后端 domain.ValidateInstanceClass 一致：允许 Docker 的规格不能是 kata，允许 SSH
 * 的规格只能是 standard（SSH 与宿主机共享内核）；gvisor / kata 提示当前可能支持该等级的机器数量
 * （需求文档 §10.2.6）。
 */
export function InstanceClassDialog({ tenant, initial, onClose }: InstanceClassDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const targets = useQuery(targetsQuery(tenant));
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
      allow_member_ssh_targets: z.boolean(),
    })
    .refine((v) => !(v.allowed_target_types.includes("docker") && v.sandbox_level === "kata"), {
      path: ["sandbox_level"],
      message: t("config:classes.validation.dockerStandard"),
    })
    .refine((v) => !(v.allowed_target_types.includes("ssh") && v.sandbox_level !== "standard"), {
      path: ["sandbox_level"],
      message: t("config:classes.validation.sshStandard"),
    })
    .refine((v) => !(v.allow_member_ssh_targets && v.sandbox_level !== "standard"), {
      path: ["allow_member_ssh_targets"],
      message: t("config:classes.validation.memberSSHStandard"),
    })
    .refine((v) => !v.default || v.allowed_project_ids.length === 0, {
      path: ["default"],
      message: t("config:classes.validation.defaultAllProjects"),
    });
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
          allow_member_ssh_targets: initial.allow_member_ssh_targets,
        }
      : {
          key: "",
          name: "",
          cpu: 2,
          memory: 4,
          disk: 20,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: false,
          allow_member_ssh_targets: false,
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
        allow_member_ssh_targets: v.allow_member_ssh_targets,
      };
      return initial
        ? api.instanceClasses.update({ path: { class: initial.id }, body })
        : api.instanceClasses.create({ body });
    },
    invalidate: [configKeys.classes(tenant)],
    success: initial ? t("config:classes.updated") : t("config:classes.created"),
    onSuccess: onClose,
  });

  const level = useWatch({ control: form.control, name: "sandbox_level" });
  const allowedTargetTypes = useWatch({ control: form.control, name: "allowed_target_types" });
  const memberSSH = useWatch({ control: form.control, name: "allow_member_ssh_targets" });
  const sshAllowed = allowedTargetTypes.includes("ssh") || memberSSH;
  // 能运行 gvisor 的是就绪的 Kubernetes 与 Docker 目标（节点需安装 runsc），kata 只有 Kubernetes；SSH 只支持 standard。
  const capable = (targets.data?.items ?? []).filter(
    (x) =>
      x.status === "ready" &&
      (x.type === "kubernetes" || (level === "gvisor" && x.type === "docker")),
  ).length;
  const { errors } = form.formState;
  const num = { valueAsNumber: true } as const;

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial ? t("config:classes.edit") : t("config:classes.create")}
          </DialogTitle>
          <DialogDescription>{t("config:classes.description")}</DialogDescription>
        </DialogHeader>
        <form
          onSubmit={form.handleSubmit((v) => save.mutate(v))}
          noValidate
          className="max-h-[70vh] overflow-y-auto"
        >
          <FieldGroup>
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
                    {TARGET_TYPES.map((x) => (
                      <Field key={x} orientation="horizontal" className="w-auto">
                        <Checkbox
                          id={`class-type-${x}`}
                          checked={field.value.includes(x)}
                          onCheckedChange={(c) => {
                            if (c && x === "ssh") {
                              form.setValue("sandbox_level", "standard", { shouldValidate: true });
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
                    ))}
                  </div>
                )}
              />
              <FieldError errors={[errors.allowed_target_types]} />
            </FieldSet>
            <Field orientation="horizontal" data-invalid={Boolean(errors.allow_member_ssh_targets)}>
              <Controller
                control={form.control}
                name="allow_member_ssh_targets"
                render={({ field }) => (
                  <Switch
                    id="class-member-ssh"
                    checked={field.value}
                    onCheckedChange={(checked) => {
                      field.onChange(checked);
                      if (checked) {
                        form.setValue("sandbox_level", "standard", { shouldValidate: true });
                      }
                    }}
                  />
                )}
              />
              <FieldContent>
                <FieldLabel htmlFor="class-member-ssh">
                  {t("config:classes.fields.memberSSH")}
                </FieldLabel>
                <FieldDescription>{t("config:classes.memberSSHHelp")}</FieldDescription>
                <FieldError errors={[errors.allow_member_ssh_targets]} />
              </FieldContent>
            </Field>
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
                        disabled={sshAllowed && l !== "standard"}
                      >
                        {l}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                )}
              />
              <FieldDescription>
                {t(sshAllowed ? "config:classes.sshSandboxHelp" : "config:classes.sandboxHelp")}
              </FieldDescription>
              <FieldError errors={[errors.sandbox_level]} />
              {level !== "standard" ? (
                <Alert>
                  <AlertDescription>
                    {t("config:classes.capableTargets", { count: capable, level })}
                    {level === "gvisor" && allowedTargetTypes.includes("docker")
                      ? ` ${t("config:classes.dockerGvisorHelp")}`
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
                    onCheckedChange={field.onChange}
                  />
                )}
              />
              <FieldLabel htmlFor="class-default">{t("config:classes.fields.default")}</FieldLabel>
            </Field>
            <FieldError errors={[errors.default]} />
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={onClose}>
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={save.isPending}>
                {save.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.save")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
