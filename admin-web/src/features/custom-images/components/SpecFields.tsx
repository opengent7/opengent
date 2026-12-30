import { PlusIcon, XIcon } from "~/components/icons";
import { useFieldArray, useFormContext, useFormState, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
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
import { Textarea } from "~/components/ui/textarea";
import {
  SELECTABLE_RUNTIME_PROVIDERS,
  type SelectableRuntimeProvider,
  type SpecFormValues,
} from "~/features/custom-images/schema";

export type WithSpec = { spec: SpecFormValues };

const LISTS = ["apt", "npm", "pip", "pathPrepend"] as const;
const LIST_FIELD_NAMES: `spec.${(typeof LISTS)[number]}`[] = [
  "spec.apt",
  "spec.npm",
  "spec.pip",
  "spec.pathPrepend",
];

const PROVIDER_LABELS: Record<SelectableRuntimeProvider, string> = {
  "claude-code": "Claude Code",
  codex: "Codex",
  opencode: "OpenCode",
  pi: "Pi",
  antigravity: "Antigravity",
};

export function SpecProvidersField() {
  const { t } = useTranslation(["customImages"]);
  const form = useFormContext<WithSpec>();
  const { errors } = useFormState({ control: form.control, name: "spec.providers" });
  const providersError = errors.spec?.providers;
  const providersMode = useWatch({ control: form.control, name: "spec.providersMode" });
  const selectedProviders = useWatch({ control: form.control, name: "spec.providers" });

  const setProvidersMode = (mode: "default" | "custom") => {
    const prevMode = providersMode;
    form.setValue("spec.providersMode", mode, { shouldDirty: true, shouldValidate: true });
    if (mode === "default") {
      form.setValue("spec.providers", [], { shouldDirty: true, shouldValidate: true });
    } else if (prevMode !== "custom") {
      form.setValue("spec.providers", [...SELECTABLE_RUNTIME_PROVIDERS], {
        shouldDirty: true,
        shouldValidate: true,
      });
    }
  };

  const toggleProvider = (provider: SelectableRuntimeProvider, checked: boolean) => {
    const current = selectedProviders ?? [];
    const next = checked
      ? [...new Set([...current, provider])]
      : current.filter((p) => p !== provider);
    form.setValue("spec.providersMode", "custom", { shouldDirty: true, shouldValidate: true });
    form.setValue("spec.providers", next, { shouldDirty: true, shouldValidate: true });
  };

  const applyProviderPreset = (providers: SelectableRuntimeProvider[]) => {
    form.setValue("spec.providersMode", "custom", { shouldDirty: true, shouldValidate: true });
    form.setValue("spec.providers", providers, { shouldDirty: true, shouldValidate: true });
  };

  return (
    <FieldSet>
      <FieldLegend variant="label">{t("customImages:spec.providers")}</FieldLegend>
      <FieldDescription>{t("customImages:spec.providersHelp")}</FieldDescription>
      <div className="flex flex-wrap gap-2">
        <Button
          type="button"
          size="sm"
          variant={providersMode === "default" ? "default" : "outline"}
          onClick={() => setProvidersMode("default")}
        >
          {t("customImages:spec.providersDefault")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant={providersMode === "custom" ? "default" : "outline"}
          onClick={() => setProvidersMode("custom")}
        >
          {t("customImages:spec.providersCustom")}
        </Button>
        {providersMode === "custom" ? (
          <Button type="button" size="sm" variant="ghost" onClick={() => applyProviderPreset([])}>
            {t("customImages:spec.providersPresetBase")}
          </Button>
        ) : null}
      </div>
      {providersMode === "custom" ? (
        <div className="mt-2 grid grid-cols-1 gap-2 rounded-lg bg-muted/40 p-3 sm:grid-cols-2">
          {SELECTABLE_RUNTIME_PROVIDERS.map((provider) => {
            const checked = (selectedProviders ?? []).includes(provider);
            const id = `spec-provider-${provider}`;
            return (
              <label
                key={provider}
                htmlFor={id}
                className="flex cursor-pointer items-center gap-2 text-sm"
              >
                <Checkbox
                  id={id}
                  checked={checked}
                  onCheckedChange={(v) => toggleProvider(provider, Boolean(v))}
                />
                <span>{PROVIDER_LABELS[provider]}</span>
                <span className="font-mono text-xs text-muted-foreground">{provider}</span>
              </label>
            );
          })}
        </div>
      ) : null}
      <FieldError errors={[providersError?.root, providersError]} />
    </FieldSet>
  );
}

export function SpecPackageListsFields() {
  const { t } = useTranslation(["customImages"]);
  const form = useFormContext<WithSpec>();
  const { errors } = useFormState({ control: form.control, name: LIST_FIELD_NAMES });
  const specErrors = errors.spec;

  return (
    <>
      {LISTS.map((name) => (
        <Field key={name} data-invalid={Boolean(specErrors?.[name])}>
          <FieldLabel htmlFor={`spec-${name}`}>{t(`customImages:spec.${name}`)}</FieldLabel>
          <Textarea
            id={`spec-${name}`}
            rows={3}
            className="font-mono"
            spellCheck={false}
            placeholder={t(`customImages:spec.${name}Placeholder`)}
            aria-invalid={Boolean(specErrors?.[name])}
            {...form.register(`spec.${name}`)}
          />
          <FieldDescription>{t(`customImages:spec.${name}Help`)}</FieldDescription>
          <FieldError errors={[specErrors?.[name]]} />
        </Field>
      ))}
    </>
  );
}

export function SpecEnvField() {
  const { t } = useTranslation(["customImages"]);
  const form = useFormContext<WithSpec>();
  const { errors } = useFormState({ control: form.control, name: "spec.env" });
  const envErrors = errors.spec?.env;
  const env = useFieldArray({ control: form.control, name: "spec.env" });

  return (
    <FieldSet>
      <FieldLegend variant="label">{t("customImages:spec.env")}</FieldLegend>
      <FieldDescription>{t("customImages:spec.envHelp")}</FieldDescription>
      <div className="flex flex-col gap-2">
        {env.fields.map((f, i) => (
          <div key={f.id} className="flex flex-col gap-1">
            <div className="flex items-start gap-2">
              <Input
                aria-label={t("customImages:spec.envName", { n: i + 1 })}
                className="w-48 font-mono"
                placeholder="JAVA_HOME"
                aria-invalid={Boolean(envErrors?.[i]?.name)}
                {...form.register(`spec.env.${i}.name`)}
              />
              <Input
                aria-label={t("customImages:spec.envValue", { n: i + 1 })}
                className="flex-1 font-mono"
                aria-invalid={Boolean(envErrors?.[i]?.value)}
                {...form.register(`spec.env.${i}.value`)}
              />
              <Button
                type="button"
                variant="ghost"
                size="icon"
                aria-label={t("customImages:spec.removeEnv", { n: i + 1 })}
                onClick={() => env.remove(i)}
              >
                <XIcon />
              </Button>
            </div>
            <FieldError errors={[envErrors?.[i]?.name, envErrors?.[i]?.value]} />
          </div>
        ))}
        <FieldError errors={[envErrors?.root, envErrors]} />
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => env.append({ name: "", value: "" })}
        >
          <PlusIcon data-icon="inline-start" />
          {t("customImages:spec.addEnv")}
        </Button>
      </div>
    </FieldSet>
  );
}

export function SpecFilesField() {
  const { t } = useTranslation(["customImages"]);
  const form = useFormContext<WithSpec>();
  const { errors } = useFormState({ control: form.control, name: "spec.files" });
  const filesErrors = errors.spec?.files;
  const files = useFieldArray({ control: form.control, name: "spec.files" });

  return (
    <FieldSet>
      <FieldLegend variant="label">{t("customImages:spec.files")}</FieldLegend>
      <FieldDescription>{t("customImages:spec.filesHelp")}</FieldDescription>
      <div className="flex flex-col gap-3">
        {files.fields.map((f, i) => (
          <div key={f.id} className="flex flex-col gap-2 rounded-lg bg-muted/40 p-3">
            <div className="flex items-start gap-2">
              <Input
                aria-label={t("customImages:spec.filePath", { n: i + 1 })}
                className="flex-1 font-mono"
                placeholder="/etc/pip.conf"
                aria-invalid={Boolean(filesErrors?.[i]?.path)}
                {...form.register(`spec.files.${i}.path`)}
              />
              <Input
                aria-label={t("customImages:spec.fileMode", { n: i + 1 })}
                className="w-24 font-mono"
                placeholder="0644"
                aria-invalid={Boolean(filesErrors?.[i]?.mode)}
                {...form.register(`spec.files.${i}.mode`)}
              />
              <Button
                type="button"
                variant="ghost"
                size="icon"
                aria-label={t("customImages:spec.removeFile", { n: i + 1 })}
                onClick={() => files.remove(i)}
              >
                <XIcon />
              </Button>
            </div>
            <Textarea
              aria-label={t("customImages:spec.fileContent", { n: i + 1 })}
              rows={4}
              className="font-mono"
              spellCheck={false}
              {...form.register(`spec.files.${i}.content`)}
            />
            <FieldError errors={[filesErrors?.[i]?.path, filesErrors?.[i]?.mode]} />
          </div>
        ))}
        <FieldError errors={[filesErrors?.root, filesErrors]} />
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => files.append({ path: "", mode: "", content: "" })}
        >
          <PlusIcon data-icon="inline-start" />
          {t("customImages:spec.addFile")}
        </Button>
      </div>
    </FieldSet>
  );
}

export function SpecRunField() {
  const { t } = useTranslation(["customImages"]);
  const form = useFormContext<WithSpec>();
  const { errors } = useFormState({ control: form.control, name: "spec.run" });
  const runErrors = errors.spec?.run;
  const run = useFieldArray({ control: form.control, name: "spec.run" });

  return (
    <FieldSet>
      <FieldLegend variant="label">{t("customImages:spec.run")}</FieldLegend>
      <FieldDescription>{t("customImages:spec.runHelp")}</FieldDescription>
      <div className="flex flex-col gap-2">
        {run.fields.map((f, i) => (
          <div key={f.id} className="flex flex-col gap-1">
            <div className="flex items-start gap-2">
              <Textarea
                aria-label={t("customImages:spec.runCommand", { n: i + 1 })}
                rows={2}
                className="flex-1 font-mono"
                spellCheck={false}
                aria-invalid={Boolean(runErrors?.[i]?.command)}
                {...form.register(`spec.run.${i}.command`)}
              />
              <Button
                type="button"
                variant="ghost"
                size="icon"
                aria-label={t("customImages:spec.removeRun", { n: i + 1 })}
                onClick={() => run.remove(i)}
              >
                <XIcon />
              </Button>
            </div>
            <FieldError errors={[runErrors?.[i]?.command]} />
          </div>
        ))}
        <FieldError errors={[runErrors?.root, runErrors]} />
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => run.append({ command: "" })}
        >
          <PlusIcon data-icon="inline-start" />
          {t("customImages:spec.addRun")}
        </Button>
      </div>
    </FieldSet>
  );
}

export function SpecFields() {
  return (
    <FieldGroup>
      <SpecProvidersField />
      <SpecPackageListsFields />
      <SpecEnvField />
      <SpecFilesField />
      <SpecRunField />
    </FieldGroup>
  );
}
