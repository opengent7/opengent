import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { configKeys } from "~/features/config/api";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type Secret = components["schemas"]["Secret"];
type SecretType = Secret["type"];

/** 与后端 domain/secret.go 一致的名称规则；保留名与前缀由后端校验（返回 INVALID_ARGUMENT）。 */
const NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;
const ENV = /^[A-Z_][A-Z0-9_]{0,127}$/;
/** 值最多 64 KiB（UTF-8 字节），描述最多 500 个字符。 */
const MAX_VALUE_BYTES = 64 * 1024;
const MAX_DESCRIPTION = 500;

type SecretDialogProps = {
  tenant: string;
  /** 新建时的作用域；项目级密钥需要 projectId。 */
  scope: "tenant" | "project";
  projectId?: string;
  initial: Secret | null;
  onClose: () => void;
};

/**
 * 新建或修改密钥（需求文档 §6.5）：值只写不读，修改时留空表示不轮换。租户级密钥可以限定项目；api_key 类型给模型供应商使用。
 */
export function SecretDialog({ tenant, scope, projectId, initial, onClose }: SecretDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const [type, setType] = useState<SecretType>(initial?.type ?? "env");
  const [name, setName] = useState(initial?.name ?? "");
  const [envName, setEnvName] = useState(initial?.env_name ?? "");
  const [fileName, setFileName] = useState(initial?.file_name ?? "");
  const [value, setValue] = useState("");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [projects, setProjects] = useState<string[]>(initial?.allowed_project_ids ?? []);
  const [error, setError] = useState<unknown>(null);

  const errors = {
    name: !NAME.test(name) ? t("config:secrets.validation.name") : null,
    env: type === "env" && !ENV.test(envName) ? t("config:secrets.validation.env") : null,
    file:
      type === "file" && fileName !== "" && !NAME.test(fileName)
        ? t("config:secrets.validation.name")
        : null,
    value:
      !initial && value === ""
        ? t("config:validation.required")
        : new TextEncoder().encode(value).length > MAX_VALUE_BYTES
          ? t("config:secrets.validation.valueTooLarge")
          : null,
  };
  const valid =
    !errors.name &&
    !errors.env &&
    !errors.file &&
    !errors.value &&
    description.length <= MAX_DESCRIPTION;
  const save = useApiMutation({
    mutationFn: () => {
      const common = {
        name,
        description,
        env_name: type === "env" ? envName : undefined,
        file_name: type === "file" ? fileName || undefined : undefined,
        allowed_project_ids: scope === "tenant" ? projects : undefined,
      };
      return initial
        ? api.secrets.update({
            path: { secret: initial.id },
            body: { ...common, value: value || undefined },
          })
        : api.secrets.create({ body: { ...common, scope, project_id: projectId, type, value } });
    },
    invalidate: [configKeys.secrets(tenant), configKeys.providers(tenant)],
    success: initial
      ? value
        ? t("config:secrets.rotated")
        : t("config:secrets.updated")
      : t("config:secrets.created"),
    onSuccess: onClose,
  });

  const types: SecretType[] = scope === "tenant" ? ["env", "file", "api_key"] : ["env", "file"];
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("config:secrets.edit", { name: initial.name })
              : t("config:secrets.create")}
          </DialogTitle>
          <DialogDescription>{t("config:secrets.writeOnly")}</DialogDescription>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field>
              <FieldLabel>{t("config:secrets.fields.type")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("config:secrets.fields.type")}
                disabled={Boolean(initial)}
                value={[type]}
                onValueChange={(v) => v[0] && setType(v[0] as SecretType)}
              >
                {types.map((x) => (
                  <ToggleGroupItem key={x} value={x}>
                    {t(`config:secrets.types.${x}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <FieldDescription>{t(`config:secrets.typeHelp.${type}`)}</FieldDescription>
            </Field>
            <Field data-invalid={Boolean(errors.name && name)}>
              <FieldLabel htmlFor="secret-name">{t("config:secrets.fields.name")}</FieldLabel>
              <Input id="secret-name" value={name} onChange={(e) => setName(e.target.value)} />
              {errors.name && name ? <FieldError>{errors.name}</FieldError> : null}
            </Field>
            {type === "env" ? (
              <Field data-invalid={Boolean(errors.env && envName)}>
                <FieldLabel htmlFor="secret-env">{t("config:secrets.fields.envName")}</FieldLabel>
                <Input
                  id="secret-env"
                  className="font-mono"
                  placeholder="GH_TOKEN"
                  value={envName}
                  onChange={(e) => setEnvName(e.target.value)}
                />
                {errors.env && envName ? <FieldError>{errors.env}</FieldError> : null}
              </Field>
            ) : null}
            {type === "file" ? (
              <Field data-invalid={Boolean(errors.file)}>
                <FieldLabel htmlFor="secret-file">{t("config:secrets.fields.fileName")}</FieldLabel>
                <Input
                  id="secret-file"
                  className="font-mono"
                  placeholder={name}
                  value={fileName}
                  onChange={(e) => setFileName(e.target.value)}
                />
                <FieldDescription>
                  {t("config:secrets.fileHelp", { name: fileName || name || "…" })}
                </FieldDescription>
                {errors.file ? <FieldError>{errors.file}</FieldError> : null}
              </Field>
            ) : null}
            <Field data-invalid={Boolean(errors.value && value)}>
              <FieldLabel htmlFor="secret-value">
                {initial ? t("config:secrets.fields.newValue") : t("config:secrets.fields.value")}
              </FieldLabel>
              <Textarea
                id="secret-value"
                rows={3}
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                placeholder={
                  initial ? t("config:secrets.keepValue", { last4: initial.last4 }) : undefined
                }
                value={value}
                onChange={(e) => setValue(e.target.value)}
              />
              {errors.value && value ? <FieldError>{errors.value}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="secret-description">
                {t("config:secrets.fields.description")}
              </FieldLabel>
              <Input
                id="secret-description"
                maxLength={MAX_DESCRIPTION}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </Field>
            {scope === "tenant" ? (
              <Field>
                <FieldLabel>{t("config:secrets.fields.projects")}</FieldLabel>
                <ProjectScopePicker
                  tenant={tenant}
                  idPrefix="secret-project"
                  label={t("config:secrets.fields.projects")}
                  value={projects}
                  onChange={setProjects}
                />
              </Field>
            ) : null}
          </FieldGroup>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
