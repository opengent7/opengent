import type { components } from "@opengent/sdk";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  KeyRoundIcon,
  PlusIcon,
  ShieldAlertIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { memo, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import {
  detectSensitiveCredential,
  isEnvPlaceholder,
  isReservedEnvName,
  splitAuthPrefix,
  suggestSecretNames,
} from "~/features/capabilities/secretFilter";
import { configKeys } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type ValueRef = components["schemas"]["SecretValueRef"];
const LITERAL = "__literal__";
const SECRET_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;
const ENV_NAME_RE = /^[A-Z_][A-Z0-9_]{0,127}$/;

type ValueRowsProps = {
  label: string;
  rows: ValueRef[];
  onChange: (rows: ValueRef[]) => void;
  secrets: { id: string; name: string }[];
  namePlaceholder: string;
  withPrefix?: boolean;
  tenant?: string;
  projectId?: string;
  serverName?: string;
  fieldKind?: "env" | "header";
  legacyPlaintextKeys?: ReadonlySet<string>;
};

export function legacyPlaintextKey(name: string, value: string): string {
  return `${name.toLowerCase()}\0${value}`;
}

type SelectOption = { value: string; label: string };
type OptionsCacheEntry = {
  localSecrets: readonly { id: string; name: string }[];
  lang: string;
  options: SelectOption[];
};

const optionsCache = new WeakMap<readonly { id: string; name: string }[], OptionsCacheEntry>();

function getValueRowOptions(
  secrets: readonly { id: string; name: string }[],
  localSecrets: readonly { id: string; name: string }[],
  lang: string,
  literalLabel: string,
  formatSecretLabel: (name: string) => string,
): SelectOption[] {
  const cached = optionsCache.get(secrets);
  if (cached && cached.localSecrets === localSecrets && cached.lang === lang) {
    return cached.options;
  }
  const labelById = new Map<string, string>();
  for (const s of secrets) {
    labelById.set(s.id, formatSecretLabel(s.name));
  }
  for (const s of localSecrets) {
    if (!labelById.has(s.id)) {
      labelById.set(s.id, formatSecretLabel(s.name));
    }
  }
  const options: SelectOption[] = [{ value: LITERAL, label: literalLabel }];
  for (const [value, label] of labelById) {
    options.push({ value, label });
  }
  optionsCache.set(secrets, { localSecrets, lang, options });
  return options;
}

type ValueRowActions = {
  patch: (i: number, patch: Partial<ValueRef>) => void;
  selectSource: (i: number, value: string) => void;
  remove: (i: number) => void;
  toggleCreate: (i: number) => void;
  cancelCreate: () => void;
  secretCreated: (
    i: number,
    created: { id: string; name: string },
    prefix: string,
    withPrefix: boolean,
  ) => void;
};

type ValueRowProps = {
  row: ValueRef;
  index: number;
  label: string;
  namePlaceholder: string;
  withPrefix: boolean;
  tenant?: string;
  projectId?: string;
  serverName?: string;
  fieldKind?: "env" | "header";
  legacyPlaintextKeys?: ReadonlySet<string>;
  options: SelectOption[];
  isCreating: boolean;
  actions: ValueRowActions;
};

const ValueRow = memo(function ValueRow({
  row: r,
  index: i,
  label,
  namePlaceholder,
  withPrefix,
  tenant,
  projectId,
  serverName,
  fieldKind,
  legacyPlaintextKeys,
  options,
  isCreating,
  actions,
}: ValueRowProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const literalVal = r.value ?? "";
  const rawSeverity =
    !r.secret_id && literalVal && fieldKind
      ? detectSensitiveCredential(r.name, literalVal, fieldKind)
      : "none";
  const isLegacy =
    rawSeverity === "block" &&
    Boolean(legacyPlaintextKeys?.has(legacyPlaintextKey(r.name, literalVal)));
  const severity = isLegacy ? "warn" : rawSeverity;
  const placeholder = isEnvPlaceholder(literalVal);

  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <Input
          aria-label={t("capabilities:mcp.rowName", { label, n: i + 1 })}
          className="w-40 font-mono"
          placeholder={namePlaceholder}
          value={r.name}
          onChange={(e) => actions.patch(i, { name: e.target.value })}
        />
        <OptionSelect
          className="w-44"
          label={t("capabilities:mcp.rowSource", { label, n: i + 1 })}
          value={r.secret_id ?? LITERAL}
          options={options}
          onChange={(v) => actions.selectSource(i, v)}
        />
        {r.secret_id ? (
          withPrefix ? (
            <Input
              aria-label={t("capabilities:mcp.rowPrefix", { label, n: i + 1 })}
              className="w-28 font-mono"
              placeholder="Bearer "
              value={r.prefix ?? ""}
              onChange={(e) => actions.patch(i, { prefix: e.target.value || undefined })}
            />
          ) : null
        ) : (
          <Input
            aria-label={t("capabilities:mcp.rowValue", { label, n: i + 1 })}
            className="w-48 flex-1 font-mono"
            aria-invalid={severity === "block"}
            value={literalVal}
            onChange={(e) => actions.patch(i, { value: e.target.value })}
          />
        )}
        <Button
          type="button"
          variant="ghost"
          size="icon"
          aria-label={t("capabilities:mcp.removeRow", { label, n: i + 1 })}
          onClick={() => actions.remove(i)}
        >
          <XIcon />
        </Button>
      </div>

      {severity !== "none" ? (
        <div
          className={
            severity === "block"
              ? "flex flex-wrap items-center justify-between gap-2 rounded-md border border-destructive/40 bg-destructive/5 px-2.5 py-1.5 text-xs text-destructive"
              : "flex flex-wrap items-center justify-between gap-2 rounded-md border bg-muted/40 px-2.5 py-1.5 text-xs text-muted-foreground"
          }
        >
          <span className="flex items-center gap-1.5">
            {severity === "block" ? (
              <ShieldAlertIcon className="size-3.5 shrink-0" />
            ) : (
              <TriangleAlertIcon className="size-3.5 shrink-0" />
            )}
            <span>
              {placeholder
                ? t("capabilities:mcp.credentialPlaceholderBlocked")
                : severity === "block"
                  ? fieldKind === "env"
                    ? t("capabilities:mcp.credentialEnvBlocked")
                    : t("capabilities:mcp.credentialHeaderBlocked")
                  : t("capabilities:mcp.credentialWarn")}
            </span>
          </span>
          {tenant ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-6 px-2 text-xs"
              onClick={() => actions.toggleCreate(i)}
            >
              <KeyRoundIcon className="mr-1 size-3" />
              {t("capabilities:mcp.saveAsSecret")}
            </Button>
          ) : null}
        </div>
      ) : null}

      {isCreating && tenant ? (
        <InlineSecretCreator
          tenant={tenant}
          projectId={projectId}
          serverName={serverName ?? ""}
          fieldName={r.name}
          initialValue={literalVal}
          withPrefix={withPrefix}
          onCancel={actions.cancelCreate}
          onCreated={(created, prefix) => actions.secretCreated(i, created, prefix, withPrefix)}
        />
      ) : null}
    </div>
  );
});

export function ValueRows({
  label,
  rows,
  onChange,
  secrets,
  namePlaceholder,
  withPrefix,
  tenant,
  projectId,
  serverName,
  fieldKind,
  legacyPlaintextKeys,
}: ValueRowsProps) {
  const { t, i18n } = useTranslation(["capabilities", "common"]);
  const [creatingRow, setCreatingRow] = useState<number | null>(null);
  const [localSecrets, setLocalSecrets] = useState<{ id: string; name: string }[]>([]);
  const latestRef = useRef({ rows, onChange });

  useLayoutEffect(() => {
    latestRef.current = { rows, onChange };
  });

  const [actions] = useState<ValueRowActions>(() => ({
    patch: (i, patch) => {
      const { rows: cur, onChange: emit } = latestRef.current;
      emit(cur.map((r, j) => (j === i ? { ...r, ...patch } : r)));
    },
    selectSource: (i, v) => {
      setCreatingRow((prev) => (prev === i ? null : prev));
      const { rows: cur, onChange: emit } = latestRef.current;
      const patch =
        v === LITERAL
          ? { secret_id: undefined, prefix: undefined }
          : { secret_id: v, value: undefined };
      emit(cur.map((r, j) => (j === i ? { ...r, ...patch } : r)));
    },
    remove: (i) => {
      setCreatingRow((prev) => (prev === i ? null : prev !== null && prev > i ? prev - 1 : prev));
      const { rows: cur, onChange: emit } = latestRef.current;
      emit(cur.filter((_, j) => j !== i));
    },
    toggleCreate: (i) => {
      setCreatingRow((prev) => (prev === i ? null : i));
    },
    cancelCreate: () => {
      setCreatingRow(null);
    },
    secretCreated: (i, created, prefix, usePrefix) => {
      setLocalSecrets((prev) => [...prev, { id: created.id, name: created.name }]);
      const { rows: cur, onChange: emit } = latestRef.current;
      emit(
        cur.map((r, j) =>
          j === i
            ? {
                ...r,
                secret_id: created.id,
                value: undefined,
                prefix: usePrefix ? prefix || undefined : undefined,
              }
            : r,
        ),
      );
      setCreatingRow(null);
    },
  }));

  const options = getValueRowOptions(
    secrets,
    localSecrets,
    i18n.resolvedLanguage ?? i18n.language,
    t("capabilities:mcp.literal"),
    (name) => t("capabilities:mcp.secret", { name }),
  );
  const usePrefix = Boolean(withPrefix);

  return (
    <div className="flex flex-col gap-2" role="group" aria-label={label}>
      {rows.map((r, i) => (
        <ValueRow
          // oxlint-disable-next-line react/no-array-index-key -- 可编辑行没有稳定 ID。
          key={i}
          row={r}
          index={i}
          label={label}
          namePlaceholder={namePlaceholder}
          withPrefix={usePrefix}
          tenant={tenant}
          projectId={projectId}
          serverName={serverName}
          fieldKind={fieldKind}
          legacyPlaintextKeys={legacyPlaintextKeys}
          options={options}
          isCreating={creatingRow === i}
          actions={actions}
        />
      ))}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="self-start"
        onClick={() => onChange([...rows, { name: "" }])}
      >
        <PlusIcon data-icon="inline-start" />
        {t("common:actions.add")}
      </Button>
    </div>
  );
}

function InlineSecretCreator({
  tenant,
  projectId,
  serverName,
  fieldName,
  initialValue,
  withPrefix,
  onCancel,
  onCreated,
}: {
  tenant: string;
  projectId?: string;
  serverName: string;
  fieldName: string;
  initialValue: string;
  withPrefix: boolean;
  onCancel: () => void;
  onCreated: (created: { id: string; name: string }, prefix: string) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const suggested = suggestSecretNames(serverName, fieldName);
  const split = withPrefix
    ? splitAuthPrefix(initialValue)
    : { prefix: "", rawSecret: initialValue.trim() };

  const [secretName, setSecretName] = useState(suggested.secretName);
  const [envName, setEnvName] = useState(suggested.envName);
  const [prefix, setPrefix] = useState(split.prefix);
  const [rawValue, setRawValue] = useState(isEnvPlaceholder(initialValue) ? "" : split.rawSecret);
  const [err, setErr] = useState<unknown>(null);

  const envReserved = isReservedEnvName(envName);
  const valid =
    SECRET_NAME_RE.test(secretName.trim()) &&
    ENV_NAME_RE.test(envName.trim()) &&
    !envReserved &&
    rawValue.trim() !== "";

  const createMut = useMutation({
    mutationFn: () =>
      api.secrets.create({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          scope: projectId ? "project" : "tenant",
          project_id: projectId,
          type: "env",
          name: secretName.trim(),
          env_name: envName.trim(),
          value: rawValue,
          description: "",
        },
      }),
    onMutate: () => setErr(null),
    onSuccess: (created) => {
      void qc.invalidateQueries({ queryKey: configKeys.secrets(tenant) });
      toast.add({
        type: "success",
        title: t("capabilities:mcp.inlineSecretCreated", { name: created.name }),
      });
      onCreated({ id: created.id, name: created.name }, prefix);
    },
    onError: (e) => setErr(e),
  });

  return (
    <div className="flex flex-col gap-2 rounded-lg border bg-muted/30 p-3 text-xs">
      <div className="font-medium">{t("capabilities:mcp.inlineSecretTitle")}</div>
      {err ? <ErrorAlert error={err} /> : null}
      <div className="grid gap-2 sm:grid-cols-2">
        <div className="flex flex-col gap-1">
          <label className="text-xs text-muted-foreground">
            {t("capabilities:mcp.inlineSecretName")}
          </label>
          <Input
            aria-label={t("capabilities:mcp.inlineSecretName")}
            className="h-7 font-mono text-xs"
            value={secretName}
            onChange={(e) => setSecretName(e.target.value)}
          />
        </div>
        <div className="flex flex-col gap-1">
          <label className="text-xs text-muted-foreground">
            {t("capabilities:mcp.inlineSecretEnvName")}
          </label>
          <Input
            aria-label={t("capabilities:mcp.inlineSecretEnvName")}
            className="h-7 font-mono text-xs"
            aria-invalid={envReserved}
            value={envName}
            onChange={(e) => setEnvName(e.target.value.toUpperCase())}
          />
          {envReserved ? (
            <span className="text-xs text-destructive">
              {t("capabilities:mcp.inlineSecretReservedEnv")}
            </span>
          ) : null}
        </div>
      </div>
      <div className="grid gap-2 sm:grid-cols-2">
        <div className="flex flex-col gap-1">
          <label className="text-xs text-muted-foreground">
            {t("capabilities:mcp.inlineSecretValue")}
          </label>
          <Input
            aria-label={t("capabilities:mcp.inlineSecretValue")}
            type="password"
            className="h-7 font-mono text-xs"
            value={rawValue}
            onChange={(e) => setRawValue(e.target.value)}
          />
        </div>
        {withPrefix ? (
          <div className="flex flex-col gap-1">
            <label className="text-xs text-muted-foreground">
              {t("capabilities:mcp.inlineSecretPrefix")}
            </label>
            <Input
              aria-label={t("capabilities:mcp.inlineSecretPrefix")}
              className="h-7 font-mono text-xs"
              placeholder="Bearer "
              value={prefix}
              onChange={(e) => setPrefix(e.target.value)}
            />
          </div>
        ) : null}
      </div>
      <div className="flex items-center justify-end gap-2">
        <Button type="button" size="sm" variant="ghost" onClick={onCancel}>
          {t("common:actions.cancel")}
        </Button>
        <Button
          type="button"
          size="sm"
          disabled={!valid || createMut.isPending}
          onClick={() => createMut.mutate()}
        >
          {createMut.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("capabilities:mcp.inlineSecretSubmit")}
        </Button>
      </div>
    </div>
  );
}
